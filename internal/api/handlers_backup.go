package api

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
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
	if bytes.HasPrefix(raw, []byte{'P', 'K', 0x03, 0x04}) {
		zr, zerr := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
		if zerr != nil {
			fail(w, 400, "فایل ZIP نامعتبر است")
			return
		}
		var found []byte
		for _, zf := range zr.File {
			if strings.HasSuffix(strings.ToLower(zf.Name), ".json") {
				rc, oerr := zf.Open()
				if oerr == nil {
					found, _ = io.ReadAll(io.LimitReader(rc, 40<<20))
					rc.Close()
					break
				}
			}
		}
		if len(found) == 0 {
			fail(w, 400, "فایل JSON بکاپ ربات داخل آرشیو ZIP یافت نشد")
			return
		}
		raw = found
	}

	counts, err := s.store.RestoreBotBackupJSON(botID, raw)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	s.bots.ReloadBot(botID)
	s.store.AddAuditLog(botID, r.Header.Get("X-MB-User"), "backup.bot_restore", fmt.Sprintf("Restored bot #%d (%v)", botID, counts), r.RemoteAddr)
	writeJSON(w, 200, map[string]any{
		"ok":      true,
		"counts":  counts,
		"message": fmt.Sprintf("بکاپ ربات #%d با موفقیت بازیابی شد! (%d سرور، %d کاربر، %d سفارش)", botID, counts["servers"], counts["users"], counts["orders"]),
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
	dbBytes, err := s.store.ReadConsistentDBBytes()
	if err != nil {
		fail(w, 500, "خطا در خواندن فایل دیتابیس")
		return
	}
	keyBytes, _ := os.ReadFile(filepath.Join(s.store.DataDir(), ".secret.key"))

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	if fw, err := zw.Create("mbot.db"); err == nil {
		_, _ = fw.Write(dbBytes)
	}
	if len(keyBytes) > 0 {
		if fw, err := zw.Create(".secret.key"); err == nil {
			_, _ = fw.Write(keyBytes)
		}
	}
	if entries, err := os.ReadDir(s.store.DataDir()); err == nil {
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			nm := e.Name()
			if strings.HasPrefix(nm, "welcome_banner") || strings.HasPrefix(nm, "qr_bg") {
				if data, rerr := os.ReadFile(filepath.Join(s.store.DataDir(), nm)); rerr == nil && len(data) > 0 {
					if fw, cerr := zw.Create("assets/" + nm); cerr == nil {
						_, _ = fw.Write(data)
					}
				}
			}
		}
	}
	_ = zw.Close()

	fn := fmt.Sprintf("mbot-master-full-%s.zip", time.Now().Format("20060102-150405"))
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", "attachment; filename="+filepath.Base(fn))
	_, _ = w.Write(buf.Bytes())
}

func (s *Server) handleRestoreFullBackup(w http.ResponseWriter, r *http.Request) {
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
	raw, err := io.ReadAll(io.LimitReader(f, 120<<20))
	if err != nil || len(raw) < 100 {
		fail(w, 400, "فایل بکاپ خالی یا ناقص است")
		return
	}

	sqliteMagic := []byte("SQLite format 3\x00")
	var dbData, keyData []byte
	assets := map[string][]byte{}

	if bytes.HasPrefix(raw, []byte{'P', 'K', 0x03, 0x04}) {
		zr, zerr := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
		if zerr != nil {
			fail(w, 400, "فایل ZIP نامعتبر است")
			return
		}
		for _, zf := range zr.File {
			if zf.FileInfo().IsDir() {
				continue
			}
			base := filepath.Base(zf.Name)
			rc, oerr := zf.Open()
			if oerr != nil {
				continue
			}
			b, _ := io.ReadAll(io.LimitReader(rc, 100<<20))
			rc.Close()
			if base == "mbot.db" || strings.HasSuffix(strings.ToLower(base), ".db") {
				dbData = b
			} else if base == ".secret.key" {
				keyData = b
			} else if strings.HasPrefix(base, "welcome_banner") || strings.HasPrefix(base, "qr_bg") {
				assets[base] = b
			}
		}
	} else {
		dbData = raw
	}

	if len(dbData) < 100 || !bytes.HasPrefix(dbData, sqliteMagic) {
		fail(w, 400, "فایل انتخاب‌شده یک دیتابیس معتبر SQLite (mbot.db) نیست")
		return
	}

	dataDir := s.store.DataDir()
	dbPath := s.store.DBPath()
	if curBytes, rerr := os.ReadFile(dbPath); rerr == nil && len(curBytes) > 0 {
		_ = os.WriteFile(filepath.Join(dataDir, fmt.Sprintf("mbot-pre-restore-%d.db.bak", time.Now().Unix())), curBytes, 0600)
	}

	tmpDB := dbPath + ".restore.tmp"
	if err := os.WriteFile(tmpDB, dbData, 0640); err != nil {
		fail(w, 500, "خطا در نوشتن فایل دیتابیس: "+err.Error())
		return
	}
	tmpKey := filepath.Join(dataDir, ".secret.key.restore.tmp")
	if len(keyData) >= 32 {
		if err := os.WriteFile(tmpKey, keyData, 0600); err != nil {
			_ = os.Remove(tmpDB)
			fail(w, 500, "خطا در نوشتن کلید رمزنگاری: "+err.Error())
			return
		}
	}
	for nm, ab := range assets {
		_ = os.WriteFile(filepath.Join(dataDir, filepath.Base(nm)), ab, 0640)
	}

	_ = s.store.Close()
	_ = os.Remove(dbPath + "-wal")
	_ = os.Remove(dbPath + "-shm")
	if err := os.Rename(tmpDB, dbPath); err != nil {
		_ = os.Remove(tmpKey)
		fail(w, 500, "جایگزینی فایل دیتابیس ناموفق بود: "+err.Error())
		return
	}
	if len(keyData) >= 32 {
		_ = os.Rename(tmpKey, filepath.Join(dataDir, ".secret.key"))
	}

	writeJSON(w, 200, map[string]any{
		"ok":      true,
		"message": "بکاپ کلی پنل مستر بازیابی شد! سرویس MBot در حال راه‌اندازی مجدد است...",
	})
	go func() {
		time.Sleep(1100 * time.Millisecond)
		if s.onRestart != nil {
			s.onRestart()
		}
	}()
}
