package api

import (
	"archive/zip"
	"bytes"
	"crypto/tls"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/htzserv/MBot/internal/version"
)

func (s *Server) handleDownloadBotBackup(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	data, err := s.store.ExportBotBackupJSON(botID)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	fn := fmt.Sprintf("mbot-bot%d-backup-%s.json", botID, time.Now().Format("20060102-150405"))
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", "attachment; filename="+filepath.Base(fn))
	_, _ = w.Write(data)
}

func (s *Server) handleRestoreBotBackup(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	r.Body = http.MaxBytesReader(w, r.Body, 40<<20)
	if err := r.ParseMultipartForm(40 << 20); err != nil {
		fail(w, 400, "فایل بکاپ نامعتبر یا بزرگ‌تر از ۴۰ مگابایت است")
		return
	}
	f, _, err := r.FormFile("file")
	if err != nil {
		fail(w, 400, "فیلد file ارسال نشده است")
		return
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 40<<20))
	if err != nil || len(raw) < 20 {
		fail(w, 400, "فایل بکاپ خالی است")
		return
	}
	botAssets := map[string][]byte{}
	if bytes.HasPrefix(raw, []byte{'P', 'K', 0x03, 0x04}) {
		zr, zerr := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
		if zerr != nil {
			fail(w, 400, "فایل ZIP نامعتبر است")
			return
		}
		preferred := fmt.Sprintf("bot-%d.json", botID)
		preferred2 := fmt.Sprintf("mbot-bot%d-backup.json", botID)
		var exactMatch, fallbackJSON []byte
		const maxBotZipTotal = 80 << 20
		var totalRead int64
		if len(zr.File) > 300 {
			fail(w, 400, "تعداد فایل‌های داخل آرشیو ZIP بیش از حد مجاز است")
			return
		}
		for _, zf := range zr.File {
			if zf.FileInfo().IsDir() {
				continue
			}
			nm := filepath.ToSlash(strings.TrimLeft(zf.Name, "/\\"))
			base := filepath.Base(nm)
			lowBase := strings.ToLower(base)
			if strings.HasPrefix(lowBase, "welcome_banner") || strings.HasPrefix(lowBase, "qr_bg") {
				// Scope restored image assets strictly to the active botID (prevent cross-tenant overwrite).
				dstName := ""
				if strings.HasPrefix(lowBase, "welcome_banner") {
					dstName = fmt.Sprintf("welcome_banner_%d.img", botID)
				} else if strings.HasPrefix(lowBase, "qr_bg") {
					dstName = fmt.Sprintf("qr_bg_%d.img", botID)
				}
				if dstName != "" {
					if rc, oerr := zf.Open(); oerr == nil {
						rem := maxBotZipTotal - totalRead
						if rem > 20<<20 {
							rem = 20 << 20
						}
						if rem > 0 {
							if ab, _ := io.ReadAll(io.LimitReader(rc, rem+1)); len(ab) > 0 && int64(len(ab)) <= rem {
								totalRead += int64(len(ab))
								ct := http.DetectContentType(ab)
								if ct == "image/png" || ct == "image/jpeg" || ct == "image/webp" {
									botAssets[dstName] = ab
								}
							}
						}
						rc.Close()
					}
				}
				continue
			}
			if !strings.HasSuffix(lowBase, ".json") || lowBase == "manifest.json" || lowBase == ".mlv2_lease.json" {
				continue
			}
			rc, oerr := zf.Open()
			if oerr != nil {
				continue
			}
			rem := maxBotZipTotal - totalRead
			if rem <= 0 {
				rc.Close()
				fail(w, 400, "حجم کل بازشده آرشیو ZIP بیش از حد مجاز است")
				return
			}
			b, _ := io.ReadAll(io.LimitReader(rc, rem+1))
			rc.Close()
			if int64(len(b)) > rem {
				fail(w, 400, "حجم کل بازشده آرشیو ZIP بیش از حد مجاز است")
				return
			}
			totalRead += int64(len(b))
			if len(b) == 0 {
				continue
			}
			if lowBase == preferred || lowBase == preferred2 {
				exactMatch = b
			} else if len(fallbackJSON) == 0 {
				fallbackJSON = b
			}
		}
		found := exactMatch
		if len(found) == 0 {
			found = fallbackJSON
		}
		if len(found) == 0 {
			fail(w, 400, "فایل JSON بکاپ ربات داخل آرشیو ZIP یافت نشد")
			return
		}
		raw = found
	}

	isSuper := r.Header.Get("X-MB-Role") == "superadmin"
	counts, err := s.store.RestoreBotBackupJSONWithRole(botID, raw, isSuper)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	for nm, ab := range botAssets {
		_ = os.WriteFile(filepath.Join(s.store.DataDir(), filepath.Base(nm)), ab, 0640)
	}
	s.bots.ReloadBot(botID)
	s.store.AddAuditLog(botID, r.Header.Get("X-MB-User"), "backup.bot_restore", fmt.Sprintf("Restored bot #%d (%v)", botID, counts), r.RemoteAddr)
	writeJSON(w, 200, map[string]any{
		"ok":      true,
		"counts":  counts,
		"message": fmt.Sprintf("بکاپ ربات #%d با موفقیت بازیابی شد! (%d سرور، %d کاربر، %d سفارش، %d آموزش)", botID, counts["servers"], counts["users"], counts["orders"], counts["tutorials"]),
	})
}

func (s *Server) handleSendBotBackupTelegram(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	if err := s.bots.SendBotJSONBackup(botID, "Manual Bot Backup"); err != nil {
		fail(w, http.StatusBadGateway, "ارسال بکاپ ربات به تلگرام ناموفق بود: "+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "message": "بکاپ اختصاصی این ربات (.zip) به تلگرام ارسال شد!"})
}

func (s *Server) handleDownloadFullBackupZip(w http.ResponseWriter, r *http.Request) {
	zipBytes, _, err := s.store.BuildFullBackupZip(version.Current, version.Commit)
	if err != nil {
		fail(w, 500, "خطا در ساخت بکاپ کامل: "+err.Error())
		return
	}
	fn := fmt.Sprintf("mbot-master-full-%s.zip", time.Now().Format("20060102-150405"))
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", "attachment; filename="+filepath.Base(fn))
	_, _ = w.Write(zipBytes)
}

func safeJoinUnder(baseDir, rel string) (string, bool) {
	cleanRel := filepath.Clean(filepath.FromSlash(strings.TrimLeft(rel, "/\\")))
	if cleanRel == "." || cleanRel == "" || strings.HasPrefix(cleanRel, "..") || filepath.IsAbs(cleanRel) {
		return "", false
	}
	dst := filepath.Join(baseDir, cleanRel)
	baseClean := filepath.Clean(baseDir) + string(os.PathSeparator)
	if !strings.HasPrefix(filepath.Clean(dst), baseClean) {
		return "", false
	}
	return dst, true
}

func (s *Server) handleRestoreFullBackup(w http.ResponseWriter, r *http.Request) {
	s.restoreMu.Lock()
	defer s.restoreMu.Unlock()
	r.Body = http.MaxBytesReader(w, r.Body, 120<<20)
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		fail(w, 400, "فایل بکاپ نامعتبر یا بزرگ‌تر از ۱۲۰ مگابایت است")
		return
	}
	f, _, err := r.FormFile("file")
	if err != nil {
		fail(w, 400, "فیلد file ارسال نشده است")
		return
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 120<<20+1))
	if err != nil || len(raw) < 100 || len(raw) > 120<<20 {
		fail(w, 400, "فایل بکاپ خالی، ناقص یا بزرگ‌تر از ۱۲۰ مگابایت است")
		return
	}

	sqliteMagic := []byte("SQLite format 3\x00")
	var dbData, keyData, tlsCrtData, tlsKeyData, leFullchain, lePrivkey, hwidData, mlv2Data []byte
	assets := map[string][]byte{}
	certSubFiles := map[string][]byte{}

	if bytes.HasPrefix(raw, []byte{'P', 'K', 0x03, 0x04}) {
		zr, zerr := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
		if zerr != nil {
			fail(w, 400, "فایل ZIP نامعتبر است")
			return
		}
		if len(zr.File) > 400 {
			fail(w, 400, "تعداد فایل‌های داخل آرشیو ZIP بیش از حد مجاز است")
			return
		}
		const maxTotalDecompressed = 160 << 20
		var totalRead int64
		for _, zf := range zr.File {
			if zf.FileInfo().IsDir() {
				continue
			}
			slashName := filepath.ToSlash(strings.TrimLeft(zf.Name, "/\\"))
			base := filepath.Base(slashName)
			rc, oerr := zf.Open()
			if oerr != nil {
				continue
			}
			rem := maxTotalDecompressed - totalRead
			if rem <= 0 {
				rc.Close()
				fail(w, 400, "حجم کل بازشده فایل ZIP بیش از سقف مجاز (۱۶۰ مگابایت) است")
				return
			}
			b, _ := io.ReadAll(io.LimitReader(rc, rem+1))
			rc.Close()
			if int64(len(b)) > rem {
				fail(w, 400, "حجم کل بازشده فایل ZIP بیش از سقف مجاز (۱۶۰ مگابایت) است")
				return
			}
			totalRead += int64(len(b))
			if len(b) == 0 {
				continue
			}
			switch {
			case base == "mbot.db" || strings.HasSuffix(strings.ToLower(base), ".db"):
				dbData = b
			case base == ".secret.key":
				keyData = b
			case base == "tls.crt" || slashName == "ssl/tls.crt":
				tlsCrtData = b
			case base == "tls.key" || slashName == "ssl/tls.key":
				tlsKeyData = b
			case strings.HasPrefix(slashName, "ssl/certs/"):
				rel := strings.TrimPrefix(slashName, "ssl/certs/")
				certSubFiles[rel] = b
			case strings.HasPrefix(slashName, "certs/") || strings.HasPrefix(slashName, "cert/"):
				rel := strings.TrimPrefix(strings.TrimPrefix(slashName, "certs/"), "cert/")
				certSubFiles[rel] = b
			case strings.HasPrefix(slashName, "ssl/letsencrypt/"):
				if base == "fullchain.pem" && len(leFullchain) == 0 {
					leFullchain = b
				} else if base == "privkey.pem" && len(lePrivkey) == 0 {
					lePrivkey = b
				}
			case base == ".hwid":
				hwidData = b
			case base == ".mlv2_lease.json":
				mlv2Data = b
			case strings.HasPrefix(base, "welcome_banner") || strings.HasPrefix(base, "qr_bg"):
				ct := http.DetectContentType(b)
				if ct == "image/png" || ct == "image/jpeg" || ct == "image/webp" {
					assets[base] = b
				}
			}
		}
	} else {
		dbData = raw
	}

	if len(tlsCrtData) == 0 && len(leFullchain) > 0 {
		tlsCrtData = leFullchain
	}
	if len(tlsKeyData) == 0 && len(lePrivkey) > 0 {
		tlsKeyData = lePrivkey
	}

	if len(dbData) < 100 || !bytes.HasPrefix(dbData, sqliteMagic) {
		fail(w, 400, "فایل انتخاب‌شده یک دیتابیس معتبر SQLite (mbot.db) نیست")
		return
	}

	dataDir := s.store.DataDir()
	dbPath := s.store.DBPath()
	tmpDB := dbPath + ".restore.tmp"
	if err := os.WriteFile(tmpDB, dbData, 0600); err != nil {
		fail(w, 500, "خطا در نوشتن فایل دیتابیس: "+err.Error())
		return
	}
	// Verify SQLite integrity & core tables BEFORE touching the live database
	if vdb, verr := sql.Open("sqlite", tmpDB); verr != nil {
		_ = os.Remove(tmpDB)
		fail(w, 400, "فایل دیتابیس قابل باز شدن نیست")
		return
	} else {
		var integrity string
		var hasBots int
		ierr := vdb.QueryRow("PRAGMA quick_check").Scan(&integrity)
		_ = vdb.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name IN ('bots','admins')").Scan(&hasBots)
		_ = vdb.Close()
		if ierr != nil || strings.ToLower(strings.TrimSpace(integrity)) != "ok" || hasBots < 2 {
			_ = os.Remove(tmpDB)
			fail(w, 400, "فایل دیتابیس سالم یا معتبر برای MBot نیست (integrity_check ناموفق)")
			return
		}
	}
	if curBytes, rerr := s.store.ReadConsistentDBBytes(); rerr == nil && len(curBytes) > 0 {
		_ = os.WriteFile(filepath.Join(dataDir, fmt.Sprintf("mbot-pre-restore-%d.db.bak", time.Now().Unix())), curBytes, 0600)
	}
	s.store.AddAuditLog(1, r.Header.Get("X-MB-User"), "backup.full_restore", fmt.Sprintf("Full system restore (%d bytes DB)", len(dbData)), r.RemoteAddr)
	tmpKey := filepath.Join(dataDir, ".secret.key.restore.tmp")
	if len(keyData) >= 32 {
		if err := os.WriteFile(tmpKey, keyData, 0600); err != nil {
			_ = os.Remove(tmpDB)
			fail(w, 500, "خطا در نوشتن کلید رمزنگاری: "+err.Error())
			return
		}
	}
	if s.bots != nil {
		s.bots.StopAll()
	}
	_ = s.store.Close()
	_ = os.Remove(dbPath + "-wal")
	_ = os.Remove(dbPath + "-shm")
	if err := os.Rename(tmpDB, dbPath); err != nil {
		_ = os.Remove(tmpDB)
		_ = os.Remove(tmpKey)
		fail(w, 500, "جایگزینی فایل دیتابیس ناموفق بود: "+err.Error())
		go func() {
			time.Sleep(500 * time.Millisecond)
			if s.onRestart != nil {
				s.onRestart()
			}
		}()
		return
	}
	if len(keyData) >= 32 {
		if kerr := os.Rename(tmpKey, filepath.Join(dataDir, ".secret.key")); kerr != nil {
			fail(w, 500, "جایگزینی کلید رمزنگاری ناموفق بود: "+kerr.Error())
			go func() {
				time.Sleep(500 * time.Millisecond)
				if s.onRestart != nil {
					s.onRestart()
				}
			}()
			return
		}
	}
	for nm, ab := range assets {
		_ = os.WriteFile(filepath.Join(dataDir, filepath.Base(nm)), ab, 0640)
	}
	restoredSSL := false
	if len(tlsCrtData) > 0 && len(tlsKeyData) > 0 {
		if _, kerr := tls.X509KeyPair(tlsCrtData, tlsKeyData); kerr == nil {
			if os.WriteFile(filepath.Join(dataDir, "tls.crt"), tlsCrtData, 0600) == nil &&
				os.WriteFile(filepath.Join(dataDir, "tls.key"), tlsKeyData, 0600) == nil {
				restoredSSL = true
			}
		}
	}
	if len(certSubFiles) > 0 {
		certsRoot := filepath.Join(dataDir, "certs")
		_ = os.MkdirAll(certsRoot, 0700)
		for rel, cb := range certSubFiles {
			if dst, ok := safeJoinUnder(certsRoot, rel); ok {
				_ = os.MkdirAll(filepath.Dir(dst), 0700)
				_ = os.WriteFile(dst, cb, 0600)
			}
		}
	}
	if len(hwidData) > 0 {
		_ = os.WriteFile(filepath.Join(dataDir, ".hwid"), hwidData, 0600)
	}
	if len(mlv2Data) > 0 {
		_ = os.WriteFile(filepath.Join(dataDir, ".mlv2_lease.json"), mlv2Data, 0600)
	}

	parts := []string{"دیتابیس"}
	if len(keyData) >= 32 {
		parts = append(parts, "کلید رمزنگاری (.secret.key)")
	}
	if restoredSSL {
		parts = append(parts, "گواهی SSL (tls.crt/tls.key)")
	}
	if len(certSubFiles) > 0 {
		parts = append(parts, fmt.Sprintf("%d فایل certs", len(certSubFiles)))
	}
	if len(assets) > 0 {
		parts = append(parts, fmt.Sprintf("%d فایل تصویر", len(assets)))
	}
	writeJSON(w, 200, map[string]any{
		"ok":      true,
		"message": "بکاپ کلی پنل مستر بازیابی شد (" + strings.Join(parts, " + ") + ")! سرویس MBot در حال راه‌اندازی مجدد است...",
	})
	go func() {
		time.Sleep(1100 * time.Millisecond)
		if s.onRestart != nil {
			s.onRestart()
		}
	}()
}
