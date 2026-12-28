package db

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"crypto/tls"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

type FullBackupSummary struct {
	FormatVersion    int      `json:"format_version"`
	Version          string   `json:"version"`
	Commit           string   `json:"commit,omitempty"`
	ExportedAt       int64    `json:"exported_at"`
	CompactMode      bool     `json:"compact_mode,omitempty"`
	SHA256DB         string   `json:"sha256_db,omitempty"`
	SHA256Key        string   `json:"sha256_key,omitempty"`
	ListenPort       string   `json:"listen_port,omitempty"`
	HasSecretKey     bool     `json:"has_secret_key"`
	HasTLSCert       bool     `json:"has_tls_cert"`
	HasTLSKey        bool     `json:"has_tls_key"`
	SSLDomain        string   `json:"ssl_domain,omitempty"`
	CertFiles        int      `json:"cert_files"`
	LetsEncryptFiles int      `json:"letsencrypt_files"`
	AssetFiles       int      `json:"asset_files"`
	HasHWID          bool     `json:"has_hwid"`
	HasMLV2Lease     bool     `json:"has_mlv2_lease"`
	AdminsCount      int      `json:"admins_count"`
	BotsCount        int      `json:"bots_count"`
	ServersCount     int      `json:"servers_count"`
	UsersCount       int      `json:"users_count"`
	OrdersCount      int      `json:"orders_count"`
	TutorialsCount   int      `json:"tutorials_count"`
	Files            []string `json:"files"`
}

type FullBackupInspectResult struct {
	FormatVersion    int    `json:"format_version"`
	Version          string `json:"version,omitempty"`
	ExportedAt       int64  `json:"exported_at,omitempty"`
	IsZip            bool   `json:"is_zip"`
	HasSecretKey     bool   `json:"has_secret_key"`
	KeyMatchesDB     bool   `json:"key_matches_db"`
	HasSSL           bool   `json:"has_ssl"`
	SSLDomain        string `json:"ssl_domain,omitempty"`
	ListenPort       string `json:"listen_port,omitempty"`
	PublicURL        string `json:"public_url,omitempty"`
	CertFiles        int    `json:"cert_files"`
	LetsEncryptFiles int    `json:"letsencrypt_files"`
	AssetFiles       int    `json:"asset_files"`
	HasHWID          bool   `json:"has_hwid"`
	HasMLV2Lease     bool   `json:"has_mlv2_lease"`
	AdminsCount      int    `json:"admins_count"`
	BotsCount        int    `json:"bots_count"`
	ServersCount     int    `json:"servers_count"`
	UsersCount       int    `json:"users_count"`
	OrdersCount      int    `json:"orders_count"`
	TutorialsCount   int    `json:"tutorials_count"`
}

type FullRestoreResult struct {
	Summary       FullBackupInspectResult `json:"summary"`
	RestoredParts []string                `json:"restored_parts"`
	RestoredPort  string                  `json:"restored_port,omitempty"`
	RestoredHTTPS bool                    `json:"restored_https"`
	RestoredDom   string                  `json:"restored_domain,omitempty"`
	PublicURL     string                  `json:"public_url,omitempty"`
}

var safeDomainRe = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?(\.[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?)+$`)

func isSafeLEDirName(dom string) bool {
	return dom != "" && !strings.Contains(dom, "..") && !strings.ContainsAny(dom, `/\`) && safeDomainRe.MatchString(dom)
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func deriveAESKeyFromRawFile(b []byte) ([]byte, error) {
	if len(b) < 32 {
		return nil, fmt.Errorf("invalid .secret.key length (%d bytes)", len(b))
	}
	if dec, derr := hex.DecodeString(strings.TrimSpace(string(b))); derr == nil && len(dec) == 32 {
		return dec, nil
	}
	h := sha256.Sum256(b)
	return h[:], nil
}

func decryptStrictWithKey(aesKey []byte, val string) (string, bool) {
	if !strings.HasPrefix(val, "enc:") {
		return val, true
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(val, "enc:"))
	if err != nil {
		return "", false
	}
	block, err := aes.NewCipher(aesKey)
	if err != nil {
		return "", false
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil || len(raw) < gcm.NonceSize() {
		return "", false
	}
	pt, err := gcm.Open(nil, raw[:gcm.NonceSize()], raw[gcm.NonceSize():], nil)
	if err != nil {
		return "", false
	}
	return string(pt), true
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

func writeFileAtomic(dst string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0750); err != nil {
		return err
	}
	tmp := dst + ".restore.tmp"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// BuildFullBackupZip creates a single complete, WAL-safe disaster-recovery archive containing:
//   - mbot.db (WAL-safe SQLite snapshot via VACUUM INTO)
//   - .secret.key (AES-GCM key needed to decrypt bot tokens, panel passwords, API tokens & settings)
//   - ssl/tls.crt, ssl/tls.key, ssl/certs/**, ssl/letsencrypt/<domain>/**
//   - assets/welcome_banner*, assets/qr_bg*
//   - .hwid, .mlv2_lease.json
//   - bots-export/bot-<id>.json (complete decrypted JSON export per bot with panel URLs, creds & tokens)
//   - manifest.json (with SHA-256 checksums) & README.txt
func (s *Store) BuildFullBackupZip(ver, commit string) ([]byte, FullBackupSummary, error) {
	return s.BuildFullBackupZipOpts(ver, commit, true)
}

func (s *Store) BuildFullBackupZipOpts(ver, commit string, includeBotJSONs bool) ([]byte, FullBackupSummary, error) {
	sum := FullBackupSummary{
		FormatVersion: 3,
		Version:       ver,
		Commit:        commit,
		ExportedAt:    time.Now().Unix(),
		CompactMode:   !includeBotJSONs,
		ListenPort:    strings.TrimSpace(s.GetSettingRaw("listen_port")),
		SSLDomain:     strings.TrimSpace(s.GetSettingRaw("ssl_domain")),
	}
	dbBytes, err := s.ReadConsistentDBBytes()
	if err != nil {
		return nil, sum, fmt.Errorf("read consistent db: %w", err)
	}
	sum.SHA256DB = sha256Hex(dbBytes)

	_ = s.db.QueryRow("SELECT COUNT(*) FROM admins").Scan(&sum.AdminsCount)
	_ = s.db.QueryRow("SELECT COUNT(*) FROM bots").Scan(&sum.BotsCount)
	_ = s.db.QueryRow("SELECT COUNT(*) FROM servers_3xui").Scan(&sum.ServersCount)
	_ = s.db.QueryRow("SELECT COUNT(*) FROM users").Scan(&sum.UsersCount)
	_ = s.db.QueryRow("SELECT COUNT(*) FROM orders").Scan(&sum.OrdersCount)
	_ = s.db.QueryRow("SELECT COUNT(*) FROM tutorials").Scan(&sum.TutorialsCount)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	var firstZipErr error
	seenZip := map[string]bool{}
	addFile := func(zipPath string, data []byte) {
		if len(data) == 0 || firstZipErr != nil {
			return
		}
		zipPath = filepath.ToSlash(strings.TrimLeft(zipPath, "/\\"))
		if seenZip[zipPath] {
			return
		}
		fw, cerr := zw.Create(zipPath)
		if cerr != nil {
			firstZipErr = cerr
			return
		}
		if _, werr := fw.Write(data); werr != nil {
			firstZipErr = werr
			return
		}
		seenZip[zipPath] = true
		sum.Files = append(sum.Files, zipPath)
	}

	// 1. WAL-safe SQLite database
	addFile("mbot.db", dbBytes)

	// 2. Encryption key (.secret.key) — essential for decrypting tokens, panel passwords & settings
	dataDir := s.DataDir()
	keyBytes, kerr := os.ReadFile(filepath.Join(dataDir, ".secret.key"))
	if kerr != nil || len(keyBytes) < 32 {
		_ = zw.Close()
		return nil, sum, fmt.Errorf("read .secret.key failed (refusing to create unrestorable backup): %v", kerr)
	}
	addFile(".secret.key", keyBytes)
	sum.HasSecretKey = true
	sum.SHA256Key = sha256Hex(keyBytes)

	// 3. SSL certificates & private keys from DataDir (tls.crt, tls.key, cert/, certs/)
	if crtBytes, cerr := os.ReadFile(filepath.Join(dataDir, "tls.crt")); cerr == nil && len(crtBytes) > 0 {
		addFile("ssl/tls.crt", crtBytes)
		sum.HasTLSCert = true
	}
	if tlsKeyBytes, terr := os.ReadFile(filepath.Join(dataDir, "tls.key")); terr == nil && len(tlsKeyBytes) > 0 {
		addFile("ssl/tls.key", tlsKeyBytes)
		sum.HasTLSKey = true
	}
	for _, sub := range []string{"certs", "cert"} {
		subDir := filepath.Join(dataDir, sub)
		if info, serr := os.Lstat(subDir); serr == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
			_ = filepath.WalkDir(subDir, func(p string, d fs.DirEntry, werr error) error {
				if werr != nil || d.IsDir() || d.Type()&os.ModeSymlink != 0 {
					return nil
				}
				rel, rerr := filepath.Rel(subDir, p)
				if rerr != nil {
					return nil
				}
				if b, ferr := os.ReadFile(p); ferr == nil && len(b) > 0 {
					addFile("ssl/certs/"+filepath.ToSlash(rel), b)
					sum.CertFiles++
				}
				return nil
			})
		}
	}

	// 4. Let's Encrypt live certificates — strictly scoped to MBot's configured ssl_domain
	if isSafeLEDirName(sum.SSLDomain) {
		dom := sum.SSLDomain
		liveDir := filepath.Join("/etc/letsencrypt/live", dom)
		if entries, lerr := os.ReadDir(liveDir); lerr == nil {
			for _, e := range entries {
				nm := e.Name()
				if e.IsDir() || strings.HasPrefix(nm, ".") || nm == "README" {
					continue
				}
				if b, rerr := os.ReadFile(filepath.Join(liveDir, nm)); rerr == nil && len(b) > 0 {
					addFile("ssl/letsencrypt/"+dom+"/"+nm, b)
					sum.LetsEncryptFiles++
				}
			}
		}
		if ren, rerr := os.ReadFile(filepath.Join("/etc/letsencrypt/renewal", dom+".conf")); rerr == nil && len(ren) > 0 {
			addFile("ssl/letsencrypt/renewal/"+dom+".conf", ren)
			sum.LetsEncryptFiles++
		}
	}

	// 5. Assets (welcome banners, QR backgrounds) & MLicense state (.hwid, .mlv2_lease.json)
	if entries, rerr := os.ReadDir(dataDir); rerr == nil {
		for _, e := range entries {
			if e.IsDir() || e.Type()&os.ModeSymlink != 0 {
				continue
			}
			nm := e.Name()
			switch {
			case strings.HasPrefix(nm, "welcome_banner") || strings.HasPrefix(nm, "qr_bg"):
				if b, ferr := os.ReadFile(filepath.Join(dataDir, nm)); ferr == nil && len(b) > 0 {
					addFile("assets/"+nm, b)
					sum.AssetFiles++
				}
			case nm == ".hwid":
				if b, ferr := os.ReadFile(filepath.Join(dataDir, nm)); ferr == nil && len(b) > 0 {
					addFile(".hwid", b)
					sum.HasHWID = true
				}
			case nm == ".mlv2_lease.json":
				if b, ferr := os.ReadFile(filepath.Join(dataDir, nm)); ferr == nil && len(b) > 0 {
					addFile(".mlv2_lease.json", b)
					sum.HasMLV2Lease = true
				}
			}
		}
	}

	// 6. Complete decrypted per-bot JSON exports (optional in compact Telegram mode)
	if includeBotJSONs {
		botsList, _ := s.ListBots(false)
		if len(botsList) == 0 {
			botsList = []BotInstance{{ID: 1}}
		}
		for _, bi := range botsList {
			raw, perr := s.exportBotBackupJSON(bi.ID, false)
			if perr != nil {
				_ = zw.Close()
				return nil, sum, fmt.Errorf("export bot #%d failed: %w", bi.ID, perr)
			}
			if len(raw) > 0 {
				addFile(fmt.Sprintf("bots-export/bot-%d.json", bi.ID), raw)
			}
		}
	}

	// 7. Manifest & README
	if mf, merr := json.MarshalIndent(sum, "", "  "); merr == nil {
		addFile("manifest.json", mf)
	}
	readme := fmt.Sprintf(
		"MBot Full System Backup (v%s %s)\n"+
			"Includes: mbot.db (WAL-safe), .secret.key, SSL certs (tls.crt/tls.key/certs/letsencrypt), assets, MLicense state, and per-bot JSON exports.\n"+
			"SECURITY WARNING: This archive contains bot tokens, panel credentials, and private TLS keys. Keep it private!\n",
		ver, commit,
	)
	addFile("README.txt", []byte(readme))

	if firstZipErr != nil {
		_ = zw.Close()
		return nil, sum, fmt.Errorf("backup zip write failed: %w", firstZipErr)
	}
	if err := zw.Close(); err != nil {
		return nil, sum, err
	}
	return buf.Bytes(), sum, nil
}

type parsedFullBackup struct {
	isZip        bool
	manifest     FullBackupSummary
	hasManifest  bool
	dbData       []byte
	keyData      []byte
	tlsCrtData   []byte
	tlsKeyData   []byte
	hwidData     []byte
	mlv2Data     []byte
	assets       map[string][]byte
	certSubFiles map[string][]byte
	leFiles      map[string][]byte // relative under /etc/letsencrypt (e.g. "live/dom/fullchain.pem", "renewal/dom.conf")
	inspect      FullBackupInspectResult
}

func parseFullBackupBytes(raw []byte, fallbackKeyPath string) (*parsedFullBackup, error) {
	if len(raw) < 100 {
		return nil, errors.New("فایل بکاپ خالی یا ناقص است")
	}
	out := &parsedFullBackup{
		assets:       map[string][]byte{},
		certSubFiles: map[string][]byte{},
		leFiles:      map[string][]byte{},
	}
	sqliteMagic := []byte("SQLite format 3\x00")
	var leFullchain, lePrivkey []byte
	var fallbackDB []byte

	if bytes.HasPrefix(raw, []byte{'P', 'K', 0x03, 0x04}) {
		out.isZip = true
		zr, zerr := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
		if zerr != nil {
			return nil, errors.New("فایل ZIP نامعتبر است")
		}
		if len(zr.File) > 500 {
			return nil, errors.New("تعداد فایل‌های داخل آرشیو ZIP بیش از حد مجاز است")
		}
		const maxTotalDecompressed = 320 << 20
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
				return nil, errors.New("حجم کل بازشده فایل ZIP بیش از سقف مجاز (۳۲۰ مگابایت) است")
			}
			b, rerr := io.ReadAll(io.LimitReader(rc, rem+1))
			rc.Close()
			if rerr != nil {
				return nil, fmt.Errorf("خطا در خواندن فایل %q داخل ZIP: %w", slashName, rerr)
			}
			if int64(len(b)) > rem {
				return nil, errors.New("حجم کل بازشده فایل ZIP بیش از سقف مجاز (۳۲۰ مگابایت) است")
			}
			totalRead += int64(len(b))
			if len(b) == 0 {
				continue
			}
			switch {
			case slashName == "manifest.json" || base == "manifest.json":
				if json.Unmarshal(b, &out.manifest) == nil {
					out.hasManifest = true
				}
			case slashName == "mbot.db" || base == "mbot.db":
				out.dbData = b
			case strings.HasSuffix(strings.ToLower(base), ".db"):
				if len(fallbackDB) == 0 {
					fallbackDB = b
				}
			case base == ".secret.key":
				out.keyData = b
			case slashName == "ssl/tls.crt" || base == "tls.crt":
				out.tlsCrtData = b
			case slashName == "ssl/tls.key" || base == "tls.key":
				out.tlsKeyData = b
			case strings.HasPrefix(slashName, "ssl/certs/"):
				rel := strings.TrimPrefix(slashName, "ssl/certs/")
				out.certSubFiles[rel] = b
			case strings.HasPrefix(slashName, "certs/") || strings.HasPrefix(slashName, "cert/"):
				rel := strings.TrimPrefix(strings.TrimPrefix(slashName, "certs/"), "cert/")
				out.certSubFiles[rel] = b
			case strings.HasPrefix(slashName, "ssl/letsencrypt/renewal/"):
				rel := strings.TrimPrefix(slashName, "ssl/letsencrypt/")
				out.leFiles[rel] = b
			case strings.HasPrefix(slashName, "ssl/letsencrypt/"):
				rel := strings.TrimPrefix(slashName, "ssl/letsencrypt/")
				out.leFiles["live/"+rel] = b
				if base == "fullchain.pem" && len(leFullchain) == 0 {
					leFullchain = b
				} else if base == "privkey.pem" && len(lePrivkey) == 0 {
					lePrivkey = b
				}
			case base == ".hwid":
				out.hwidData = b
			case base == ".mlv2_lease.json":
				out.mlv2Data = b
			case strings.HasPrefix(base, "welcome_banner") || strings.HasPrefix(base, "qr_bg"):
				ct := http.DetectContentType(b)
				if strings.HasPrefix(ct, "image/") {
					out.assets[base] = b
				}
			}
		}
		if len(out.dbData) == 0 {
			out.dbData = fallbackDB
		}
	} else {
		out.dbData = raw
	}

	if len(out.tlsCrtData) == 0 && len(leFullchain) > 0 {
		out.tlsCrtData = leFullchain
	}
	if len(out.tlsKeyData) == 0 && len(lePrivkey) > 0 {
		out.tlsKeyData = lePrivkey
	}

	if len(out.dbData) < 100 || !bytes.HasPrefix(out.dbData, sqliteMagic) {
		return nil, errors.New("فایل انتخاب‌شده یک دیتابیس معتبر SQLite (mbot.db) نیست")
	}

	// Verify manifest SHA-256 checksums when present
	if out.hasManifest {
		if out.manifest.SHA256DB != "" && sha256Hex(out.dbData) != out.manifest.SHA256DB {
			return nil, errors.New("چک‌سام فایل دیتابیس (mbot.db) مطابقت ندارد — فایل بکاپ خراب یا ناقص است")
		}
		if out.manifest.SHA256Key != "" && len(out.keyData) > 0 && sha256Hex(out.keyData) != out.manifest.SHA256Key {
			return nil, errors.New("چک‌سام کلید رمزنگاری (.secret.key) مطابقت ندارد — فایل بکاپ خراب است")
		}
	}

	// Verify SQLite integrity, schema, stats, and decryption compatibility in an isolated temp file
	tmpDir, err := os.MkdirTemp("", "mbot-inspect-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)
	tmpDB := filepath.Join(tmpDir, "mbot.db")
	if err := os.WriteFile(tmpDB, out.dbData, 0600); err != nil {
		return nil, err
	}

	vdb, err := sql.Open("sqlite", tmpDB+"?_pragma=query_only(ON)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, errors.New("فایل دیتابیس قابل باز شدن نیست")
	}
	defer vdb.Close()

	var integrity string
	if err := vdb.QueryRow("PRAGMA quick_check").Scan(&integrity); err != nil || !strings.EqualFold(strings.TrimSpace(integrity), "ok") {
		return nil, errors.New("فایل دیتابیس سالم نیست (integrity check ناموفق)")
	}
	var coreTables int
	_ = vdb.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name IN ('bots','admins','settings')").Scan(&coreTables)
	if coreTables < 3 {
		return nil, errors.New("فایل انتخاب‌شده یک دیتابیس معتبر MBot نیست")
	}

	ins := FullBackupInspectResult{
		FormatVersion:    out.manifest.FormatVersion,
		Version:          out.manifest.Version,
		ExportedAt:       out.manifest.ExportedAt,
		IsZip:            out.isZip,
		HasSecretKey:     len(out.keyData) >= 32,
		CertFiles:        len(out.certSubFiles),
		LetsEncryptFiles: len(out.leFiles),
		AssetFiles:       len(out.assets),
		HasHWID:          len(out.hwidData) > 0,
		HasMLV2Lease:     len(out.mlv2Data) > 0,
	}
	_ = vdb.QueryRow("SELECT COUNT(*) FROM admins").Scan(&ins.AdminsCount)
	_ = vdb.QueryRow("SELECT COUNT(*) FROM bots").Scan(&ins.BotsCount)
	_ = vdb.QueryRow("SELECT COUNT(*) FROM servers_3xui").Scan(&ins.ServersCount)
	_ = vdb.QueryRow("SELECT COUNT(*) FROM users").Scan(&ins.UsersCount)
	_ = vdb.QueryRow("SELECT COUNT(*) FROM orders").Scan(&ins.OrdersCount)
	_ = vdb.QueryRow("SELECT COUNT(*) FROM tutorials").Scan(&ins.TutorialsCount)
	_ = vdb.QueryRow("SELECT v FROM settings WHERE k='ssl_domain'").Scan(&ins.SSLDomain)
	_ = vdb.QueryRow("SELECT v FROM settings WHERE k='listen_port'").Scan(&ins.ListenPort)
	ins.SSLDomain = strings.TrimSpace(ins.SSLDomain)
	ins.ListenPort = strings.TrimSpace(ins.ListenPort)
	if ins.ListenPort == "" {
		ins.ListenPort = strings.TrimSpace(out.manifest.ListenPort)
	}
	if len(out.tlsCrtData) > 0 && len(out.tlsKeyData) > 0 {
		if _, kerr := tls.X509KeyPair(out.tlsCrtData, out.tlsKeyData); kerr == nil {
			ins.HasSSL = true
		}
	}

	// Verify encryption key actually decrypts encrypted settings/tokens/passwords inside this DB!
	effectiveKeyRaw := out.keyData
	if len(effectiveKeyRaw) < 32 && fallbackKeyPath != "" {
		if kb, rerr := os.ReadFile(fallbackKeyPath); rerr == nil && len(kb) >= 32 {
			effectiveKeyRaw = kb
		}
	}
	var sampleVals []string
	if rows, qerr := vdb.Query("SELECT settings_enc, bot_token_enc FROM bots ORDER BY id ASC LIMIT 5"); qerr == nil {
		for rows.Next() {
			var a, b string
			if rows.Scan(&a, &b) == nil {
				if strings.HasPrefix(a, "enc:") {
					sampleVals = append(sampleVals, a)
				}
				if strings.HasPrefix(b, "enc:") {
					sampleVals = append(sampleVals, b)
				}
			}
		}
		rows.Close()
	}
	if rows, qerr := vdb.Query("SELECT password_enc, api_token_enc FROM servers_3xui ORDER BY id ASC LIMIT 5"); qerr == nil {
		for rows.Next() {
			var a, b string
			if rows.Scan(&a, &b) == nil {
				if strings.HasPrefix(a, "enc:") {
					sampleVals = append(sampleVals, a)
				}
				if strings.HasPrefix(b, "enc:") {
					sampleVals = append(sampleVals, b)
				}
			}
		}
		rows.Close()
	}

	if len(sampleVals) == 0 {
		ins.KeyMatchesDB = len(effectiveKeyRaw) >= 32
	} else if len(effectiveKeyRaw) >= 32 {
		if aesKey, kerr := deriveAESKeyFromRawFile(effectiveKeyRaw); kerr == nil {
			allOK := true
			for idx, encVal := range sampleVals {
				plain, ok := decryptStrictWithKey(aesKey, encVal)
				if !ok {
					allOK = false
					break
				}
				if idx == 0 && ins.PublicURL == "" {
					var st Settings
					if json.Unmarshal([]byte(plain), &st) == nil && strings.TrimSpace(st.PublicURL) != "" {
						ins.PublicURL = strings.TrimSpace(st.PublicURL)
					}
				}
			}
			ins.KeyMatchesDB = allOK
		}
	}

	out.inspect = ins
	return out, nil
}

// InspectFullBackupBytes validates a full MBot backup (.zip or .db) without modifying live files.
func InspectFullBackupBytes(raw []byte, existingKeyPath string) (FullBackupInspectResult, error) {
	parsed, err := parseFullBackupBytes(raw, existingKeyPath)
	if err != nil {
		return FullBackupInspectResult{}, err
	}
	return parsed.inspect, nil
}

// ReconcileHostPort updates /etc/systemd/system/mbot.service port and opens the restored TCP port in the host firewall on Linux.
func ReconcileHostPort(portStr string) {
	if runtime.GOOS != "linux" {
		return
	}
	p, err := strconv.Atoi(strings.TrimSpace(portStr))
	if err != nil || p < 1 || p > 65535 {
		return
	}
	cmd := fmt.Sprintf(`PORT=%d
if command -v ufw >/dev/null 2>&1 && ufw status 2>/dev/null | grep -qi '^Status: active'; then
  ufw allow "${PORT}/tcp" >/dev/null 2>&1 || true
fi
if command -v firewall-cmd >/dev/null 2>&1 && firewall-cmd --state >/dev/null 2>&1; then
  firewall-cmd --add-port="${PORT}/tcp" --permanent >/dev/null 2>&1 || true
  firewall-cmd --reload >/dev/null 2>&1 || true
fi
for ipt in iptables ip6tables; do
  command -v "$ipt" >/dev/null 2>&1 || continue
  "$ipt" -w 2 -C INPUT -p tcp --dport "$PORT" -j ACCEPT 2>/dev/null || "$ipt" -w 2 -I INPUT -p tcp --dport "$PORT" -j ACCEPT 2>/dev/null || true
done
if [ -f /etc/systemd/system/mbot.service ]; then
  sed -i -E "s/MBOT_PORT=[0-9]+/MBOT_PORT=${PORT}/g; s/--port[[:space:]]+[0-9]+/--port ${PORT}/g; s/-port[[:space:]]+[0-9]+/-port ${PORT}/g" /etc/systemd/system/mbot.service 2>/dev/null || true
  systemctl daemon-reload 2>/dev/null || true
fi`, p)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, _ = exec.CommandContext(ctx, "bash", "-c", cmd).CombinedOutput()
}

// ApplyFullBackupToDir validates and atomically restores a full MBot backup (.zip or same-key .db) into dataDir.
// preSwapHook is invoked ONLY after all integrity, checksum, and decryption checks succeed, right before closing/swapping files.
func ApplyFullBackupToDir(dataDir string, raw []byte, preSwapHook func() error) (FullRestoreResult, error) {
	var res FullRestoreResult
	keyPath := filepath.Join(dataDir, ".secret.key")
	parsed, err := parseFullBackupBytes(raw, keyPath)
	if err != nil {
		return res, err
	}
	if !parsed.inspect.KeyMatchesDB {
		if !parsed.inspect.HasSecretKey {
			return res, errors.New("فایل بکاپ فاقد کلید رمزنگاری (.secret.key) است و با کلید این سرور همخوانی ندارد؛ برای جلوگیری از پاک‌شدن توکن‌ها و رمزها، حتماً فایل بکاپ کامل (.zip) را آپلود کنید")
		}
		return res, errors.New("کلید رمزنگاری (.secret.key) داخل بکاپ قادر به رمزگشایی دیتابیس نیست؛ فایل بکاپ ناسازگار یا خراب است")
	}

	if err := os.MkdirAll(dataDir, 0750); err != nil {
		return res, fmt.Errorf("create data dir: %w", err)
	}

	dbPath := filepath.Join(dataDir, "mbot.db")
	tmpDB := dbPath + ".restore.tmp"
	tmpKey := keyPath + ".restore.tmp"
	if err := os.WriteFile(tmpDB, parsed.dbData, 0600); err != nil {
		return res, fmt.Errorf("write staged db: %w", err)
	}
	if len(parsed.keyData) >= 32 {
		if err := os.WriteFile(tmpKey, parsed.keyData, 0600); err != nil {
			_ = os.Remove(tmpDB)
			return res, fmt.Errorf("write staged secret key: %w", err)
		}
	}

	// Stop live services / take WAL-safe pre-restore snapshot / close Store
	if preSwapHook != nil {
		if err := preSwapHook(); err != nil {
			_ = os.Remove(tmpDB)
			_ = os.Remove(tmpKey)
			return res, err
		}
	}

	// Backup existing key so we can roll back if DB rename fails
	var prevKeyBackup string
	if len(parsed.keyData) >= 32 {
		if curKey, kerr := os.ReadFile(keyPath); kerr == nil && len(curKey) > 0 {
			prevKeyBackup = keyPath + ".pre-restore.bak"
			_ = os.WriteFile(prevKeyBackup, curKey, 0600)
		}
	}

	// Remove stale WAL/SHM before swapping DB so old frames can never replay onto restored DB
	_ = os.Remove(dbPath + "-wal")
	_ = os.Remove(dbPath + "-shm")

	if len(parsed.keyData) >= 32 {
		if err := os.Rename(tmpKey, keyPath); err != nil {
			_ = os.Remove(tmpDB)
			_ = os.Remove(tmpKey)
			return res, fmt.Errorf("جایگزینی کلید رمزنگاری ناموفق بود: %w", err)
		}
	}
	if err := os.Rename(tmpDB, dbPath); err != nil {
		_ = os.Remove(tmpDB)
		// Rollback key if we already replaced it
		if prevKeyBackup != "" {
			if bk, berr := os.ReadFile(prevKeyBackup); berr == nil && len(bk) > 0 {
				_ = writeFileAtomic(keyPath, bk, 0600)
			}
		}
		return res, fmt.Errorf("جایگزینی فایل دیتابیس ناموفق بود: %w", err)
	}
	_ = os.Remove(dbPath + "-wal")
	_ = os.Remove(dbPath + "-shm")

	// Restore assets, SSL certificates, certs directory, Let's Encrypt files & MLicense state
	if parsed.isZip {
		// Clean stale welcome banners & QR backgrounds from target server before restoring backup's assets
		if ents, rerr := os.ReadDir(dataDir); rerr == nil {
			for _, e := range ents {
				if e.IsDir() {
					continue
				}
				nm := e.Name()
				if strings.HasPrefix(nm, "welcome_banner") || strings.HasPrefix(nm, "qr_bg") {
					_ = os.Remove(filepath.Join(dataDir, nm))
				}
			}
		}
		for nm, ab := range parsed.assets {
			_ = writeFileAtomic(filepath.Join(dataDir, filepath.Base(nm)), ab, 0640)
		}

		// Sync panel TLS: write if valid in backup, or remove stale certs if backup was plain HTTP
		if parsed.inspect.HasSSL {
			if writeFileAtomic(filepath.Join(dataDir, "tls.crt"), parsed.tlsCrtData, 0600) == nil &&
				writeFileAtomic(filepath.Join(dataDir, "tls.key"), parsed.tlsKeyData, 0600) == nil {
				res.RestoredHTTPS = true
			}
		} else {
			_ = os.Remove(filepath.Join(dataDir, "tls.crt"))
			_ = os.Remove(filepath.Join(dataDir, "tls.key"))
			res.RestoredHTTPS = false
		}

		certsRoot := filepath.Join(dataDir, "certs")
		if len(parsed.certSubFiles) > 0 {
			_ = os.RemoveAll(certsRoot)
			_ = os.MkdirAll(certsRoot, 0700)
			for rel, cb := range parsed.certSubFiles {
				if dst, ok := safeJoinUnder(certsRoot, rel); ok {
					_ = writeFileAtomic(dst, cb, 0600)
				}
			}
		} else {
			_ = os.RemoveAll(certsRoot)
		}

		// Best-effort restore of Let's Encrypt live/renewal files for the backed-up ssl_domain on Linux
		if runtime.GOOS == "linux" && len(parsed.leFiles) > 0 && isSafeLEDirName(parsed.inspect.SSLDomain) {
			dom := parsed.inspect.SSLDomain
			for rel, lb := range parsed.leFiles {
				cleanRel := filepath.ToSlash(strings.TrimLeft(rel, "/"))
				if strings.HasPrefix(cleanRel, "live/"+dom+"/") || cleanRel == "renewal/"+dom+".conf" {
					if dst, ok := safeJoinUnder("/etc/letsencrypt", cleanRel); ok {
						_ = writeFileAtomic(dst, lb, 0600)
					}
				}
			}
		}

		if len(parsed.hwidData) > 0 {
			_ = writeFileAtomic(filepath.Join(dataDir, ".hwid"), parsed.hwidData, 0600)
		}
		if len(parsed.mlv2Data) > 0 {
			_ = writeFileAtomic(filepath.Join(dataDir, ".mlv2_lease.json"), parsed.mlv2Data, 0600)
		}
	} else {
		_, e1 := os.Stat(filepath.Join(dataDir, "tls.crt"))
		_, e2 := os.Stat(filepath.Join(dataDir, "tls.key"))
		res.RestoredHTTPS = (e1 == nil && e2 == nil)
	}

	if parsed.inspect.ListenPort != "" {
		ReconcileHostPort(parsed.inspect.ListenPort)
	}

	parts := []string{"دیتابیس (mbot.db)"}
	if len(parsed.keyData) >= 32 {
		parts = append(parts, "کلید رمزنگاری (.secret.key)")
	}
	if res.RestoredHTTPS {
		parts = append(parts, "گواهی SSL (tls.crt/tls.key)")
	}
	if len(parsed.certSubFiles) > 0 {
		parts = append(parts, fmt.Sprintf("%d فایل certs", len(parsed.certSubFiles)))
	}
	if len(parsed.assets) > 0 {
		parts = append(parts, fmt.Sprintf("%d فایل تصویر", len(parsed.assets)))
	}
	if len(parsed.hwidData) > 0 || len(parsed.mlv2Data) > 0 {
		parts = append(parts, "وضعیت لایسنس MLV2")
	}

	res.Summary = parsed.inspect
	res.RestoredParts = parts
	res.RestoredPort = parsed.inspect.ListenPort
	res.RestoredDom = parsed.inspect.SSLDomain
	res.PublicURL = parsed.inspect.PublicURL
	return res, nil
}
