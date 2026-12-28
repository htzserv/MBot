package api

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/htzserv/MBot/internal/db"
	"github.com/htzserv/MBot/internal/version"
)

func (s *Server) handleDownloadBotBackup(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	if strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("format")), "json") {
		data, err := s.store.ExportBotBackupJSON(botID)
		if err != nil {
			fail(w, 500, err.Error())
			return
		}
		fn := fmt.Sprintf("mbot-bot%d-backup-%s.json", botID, time.Now().Format("20060102-150405"))
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Content-Disposition", "attachment; filename="+filepath.Base(fn))
		_, _ = w.Write(data)
		return
	}
	zipBytes, err := s.store.BuildBotBackupZip(botID)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	fn := fmt.Sprintf("mbot-bot%d-backup-%s.zip", botID, time.Now().Format("20060102-150405"))
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", "attachment; filename="+filepath.Base(fn))
	_, _ = w.Write(zipBytes)
}

func (s *Server) handleRestoreBotBackup(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	r.Body = http.MaxBytesReader(w, r.Body, 64<<20)
	if err := r.ParseMultipartForm(40 << 20); err != nil {
		fail(w, 400, "فایل بکاپ نامعتبر یا بزرگ‌تر از ۶۴ مگابایت است")
		return
	}
	f, _, err := r.FormFile("file")
	if err != nil {
		fail(w, 400, "فیلد file ارسال نشده است")
		return
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 64<<20))
	if err != nil || len(raw) < 20 {
		fail(w, 400, "فایل بکاپ خالی است")
		return
	}

	rawAssets := map[string][]byte{}
	if bytes.HasPrefix(raw, []byte{'P', 'K', 0x03, 0x04}) {
		zr, zerr := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
		if zerr != nil {
			fail(w, 400, "فایل ZIP نامعتبر است")
			return
		}
		preferred := fmt.Sprintf("bot-%d.json", botID)
		preferred2 := fmt.Sprintf("mbot-bot%d-backup.json", botID)
		var exactMatch, fallbackJSON []byte
		const maxBotZipTotal = 128 << 20
		var totalRead int64
		if len(zr.File) > 400 {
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
				if rc, oerr := zf.Open(); oerr == nil {
					rem := maxBotZipTotal - totalRead
					if rem > 20<<20 {
						rem = 20 << 20
					}
					if rem > 0 {
						if ab, _ := io.ReadAll(io.LimitReader(rc, rem+1)); len(ab) > 0 && int64(len(ab)) <= rem {
							totalRead += int64(len(ab))
							if strings.HasPrefix(http.DetectContentType(ab), "image/") {
								rawAssets[lowBase] = ab
							}
						}
					}
					rc.Close()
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

	// Determine source bot ID from JSON so we only restore the matching bot's banner/QR from multi-bot ZIPs
	var metaHdr struct {
		SourceBotID int64 `json:"source_bot_id"`
	}
	_ = json.Unmarshal(raw, &metaHdr)
	srcID := metaHdr.SourceBotID
	if srcID <= 0 {
		srcID = botID
	}

	isSuper := r.Header.Get("X-MB-Role") == "superadmin"
	counts, err := s.store.RestoreBotBackupJSONWithRole(botID, raw, isSuper)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}

	pickAsset := func(prefix string) []byte {
		if ab, ok := rawAssets[fmt.Sprintf("%s_%d.img", prefix, srcID)]; ok && len(ab) > 0 {
			return ab
		}
		if srcID == 1 {
			if ab, ok := rawAssets[prefix+".img"]; ok && len(ab) > 0 {
				return ab
			}
		}
		var matches [][]byte
		for k, v := range rawAssets {
			if strings.HasPrefix(k, prefix) && len(v) > 0 {
				matches = append(matches, v)
			}
		}
		if len(matches) == 1 {
			return matches[0]
		}
		return nil
	}
	writeBotAsset := func(dstName string, data []byte) {
		if len(data) == 0 {
			return
		}
		dst := filepath.Join(s.store.DataDir(), dstName)
		tmp := dst + ".restore.tmp"
		if os.WriteFile(tmp, data, 0640) == nil {
			if os.Rename(tmp, dst) != nil {
				_ = os.Remove(tmp)
			}
		}
	}
	writeBotAsset(fmt.Sprintf("welcome_banner_%d.img", botID), pickAsset("welcome_banner"))
	writeBotAsset(fmt.Sprintf("qr_bg_%d.img", botID), pickAsset("qr_bg"))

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

func readUploadedBackupBytes(w http.ResponseWriter, r *http.Request, maxMB int64) ([]byte, bool) {
	limit := maxMB << 20
	r.Body = http.MaxBytesReader(w, r.Body, limit+4<<20)
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		fail(w, 400, fmt.Sprintf("فایل بکاپ نامعتبر یا بزرگ‌تر از %d مگابایت است", maxMB))
		return nil, false
	}
	f, _, err := r.FormFile("file")
	if err != nil {
		fail(w, 400, "فیلد file ارسال نشده است")
		return nil, false
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(raw) < 100 || int64(len(raw)) > limit {
		fail(w, 400, fmt.Sprintf("فایل بکاپ خالی، ناقص یا بزرگ‌تر از %d مگابایت است", maxMB))
		return nil, false
	}
	return raw, true
}

func (s *Server) handleSetupInspectBackup(w http.ResponseWriter, r *http.Request) {
	if !s.checkRateLimitBucket("setup", clientIPKey(r), 15, 15*time.Minute) {
		fail(w, http.StatusTooManyRequests, "تعداد تلاش‌ها زیاد است؛ ۱۵ دقیقه صبر کنید")
		return
	}
	if s.store.HasAdmin() {
		fail(w, http.StatusForbidden, "راه‌اندازی اولیه قبلاً تکمیل شده است")
		return
	}
	s.handleInspectFullBackup(w, r)
}

func (s *Server) handleInspectFullBackup(w http.ResponseWriter, r *http.Request) {
	raw, ok := readUploadedBackupBytes(w, r, 200)
	if !ok {
		return
	}
	ins, err := db.InspectFullBackupBytes(raw, filepath.Join(s.store.DataDir(), ".secret.key"))
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{
		"ok":      true,
		"summary": ins,
	})
}

func (s *Server) handleSetupRestore(w http.ResponseWriter, r *http.Request) {
	if !s.checkRateLimitBucket("setup", clientIPKey(r), 10, 15*time.Minute) {
		fail(w, http.StatusTooManyRequests, "تعداد تلاش‌ها زیاد است؛ ۱۵ دقیقه صبر کنید")
		return
	}
	s.setupMu.Lock()
	defer s.setupMu.Unlock()
	if s.store.HasAdmin() {
		fail(w, http.StatusForbidden, "راه‌اندازی اولیه قبلاً تکمیل شده است")
		return
	}
	s.executeFullRestore(w, r, true)
}

func (s *Server) handleRestoreFullBackup(w http.ResponseWriter, r *http.Request) {
	s.executeFullRestore(w, r, false)
}

func (s *Server) executeFullRestore(w http.ResponseWriter, r *http.Request, isSetup bool) {
	s.restoreMu.Lock()
	defer s.restoreMu.Unlock()

	raw, ok := readUploadedBackupBytes(w, r, 200)
	if !ok {
		return
	}

	dataDir := s.store.DataDir()
	hookCalled := false
	res, err := db.ApplyFullBackupToDir(dataDir, raw, func() error {
		hookCalled = true
		if curBytes, rerr := s.store.ReadConsistentDBBytes(); rerr == nil && len(curBytes) > 0 {
			_ = os.WriteFile(filepath.Join(dataDir, fmt.Sprintf("mbot-pre-restore-%d.db.bak", time.Now().Unix())), curBytes, 0600)
		}
		if !isSetup {
			s.store.AddAuditLog(1, r.Header.Get("X-MB-User"), "backup.full_restore", fmt.Sprintf("Full system restore (%d bytes upload)", len(raw)), r.RemoteAddr)
		}
		if s.beforeRestore != nil {
			s.beforeRestore()
		} else if s.bots != nil {
			s.bots.StopAll()
		}
		_ = s.store.Close()
		return nil
	})
	if err != nil {
		code := 400
		if hookCalled {
			code = 500
		}
		fail(w, code, err.Error())
		if hookCalled {
			go func() {
				time.Sleep(600 * time.Millisecond)
				if s.onRestart != nil {
					s.onRestart()
				}
			}()
		}
		return
	}

	restoredPort := res.RestoredPort
	if restoredPort == "" {
		restoredPort = s.listenPort
	}
	writeJSON(w, 200, map[string]any{
		"ok":              true,
		"restarting":      true,
		"restored_port":   restoredPort,
		"restored_https":  res.RestoredHTTPS,
		"restored_domain": res.RestoredDom,
		"public_url":      res.PublicURL,
		"summary":         res.Summary,
		"message":         "بکاپ کلی پنل مستر بازیابی شد (" + strings.Join(res.RestoredParts, " + ") + ")! سرویس MBot در حال راه‌اندازی مجدد است...",
	})
	go func() {
		time.Sleep(1000 * time.Millisecond)
		if s.onRestart != nil {
			s.onRestart()
		}
	}()
}
