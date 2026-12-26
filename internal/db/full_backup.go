package db

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

type FullBackupSummary struct {
	FormatVersion    int      `json:"format_version"`
	Version          string   `json:"version"`
	Commit           string   `json:"commit,omitempty"`
	ExportedAt       int64    `json:"exported_at"`
	HasSecretKey     bool     `json:"has_secret_key"`
	HasTLSCert       bool     `json:"has_tls_cert"`
	HasTLSKey        bool     `json:"has_tls_key"`
	SSLDomain        string   `json:"ssl_domain,omitempty"`
	CertFiles        int      `json:"cert_files"`
	LetsEncryptFiles int      `json:"letsencrypt_files"`
	AssetFiles       int      `json:"asset_files"`
	HasHWID          bool     `json:"has_hwid"`
	HasMLV2Lease     bool     `json:"has_mlv2_lease"`
	BotsCount        int      `json:"bots_count"`
	ServersCount     int      `json:"servers_count"`
	UsersCount       int      `json:"users_count"`
	OrdersCount      int      `json:"orders_count"`
	TutorialsCount   int      `json:"tutorials_count"`
	Files            []string `json:"files"`
}

// BuildFullBackupZip creates a single complete, WAL-safe disaster-recovery archive containing:
//   - mbot.db (WAL-safe SQLite snapshot via VACUUM INTO)
//   - .secret.key (AES-GCM key needed to decrypt bot tokens, panel passwords, API tokens & settings)
//   - ssl/tls.crt, ssl/tls.key, ssl/certs/**, ssl/letsencrypt/<domain>/**
//   - assets/welcome_banner*, assets/qr_bg*
//   - .hwid, .mlv2_lease.json
//   - bots-export/bot-<id>.json (complete decrypted JSON export per bot with panel URLs, creds & tokens)
//   - manifest.json & README.txt
var safeDomainRe = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?(\.[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?)+$`)

func isSafeLEDirName(dom string) bool {
	return dom != "" && !strings.Contains(dom, "..") && !strings.ContainsAny(dom, `/\`) && safeDomainRe.MatchString(dom)
}

func (s *Store) BuildFullBackupZip(ver, commit string) ([]byte, FullBackupSummary, error) {
	sum := FullBackupSummary{
		FormatVersion: 2,
		Version:       ver,
		Commit:        commit,
		ExportedAt:    time.Now().Unix(),
		SSLDomain:     strings.TrimSpace(s.GetSettingRaw("ssl_domain")),
	}
	dbBytes, err := s.ReadConsistentDBBytes()
	if err != nil {
		return nil, sum, fmt.Errorf("read consistent db: %w", err)
	}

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
	if keyBytes, kerr := os.ReadFile(filepath.Join(dataDir, ".secret.key")); kerr == nil && len(keyBytes) > 0 {
		addFile(".secret.key", keyBytes)
		sum.HasSecretKey = true
	}

	// 3. SSL certificates & private keys from DataDir (tls.crt, tls.key, cert/, certs/)
	if crtBytes, cerr := os.ReadFile(filepath.Join(dataDir, "tls.crt")); cerr == nil && len(crtBytes) > 0 {
		addFile("ssl/tls.crt", crtBytes)
		sum.HasTLSCert = true
	}
	if keyBytes, kerr := os.ReadFile(filepath.Join(dataDir, "tls.key")); kerr == nil && len(keyBytes) > 0 {
		addFile("ssl/tls.key", keyBytes)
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

	// 4. Let's Encrypt live certificates — strictly scoped to MBot's configured ssl_domain (never other host domains)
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

	// 6. Complete decrypted per-bot JSON exports (panel URLs, usernames, passwords, API tokens, bot tokens, settings, tutorials, users, orders, payments)
	botsList, _ := s.ListBots(false)
	if len(botsList) == 0 {
		botsList = []BotInstance{{ID: 1}}
	}
	for _, bi := range botsList {
		raw, perr := s.ExportBotBackupJSON(bi.ID)
		if perr != nil || len(raw) == 0 {
			if perr != nil {
				return nil, sum, fmt.Errorf("export bot #%d failed: %w", bi.ID, perr)
			}
			continue
		}
		addFile(fmt.Sprintf("bots-export/bot-%d.json", bi.ID), raw)
		sum.BotsCount++
		var pkg BotBackupPackage
		if json.Unmarshal(raw, &pkg) == nil {
			sum.ServersCount += len(pkg.Servers)
			sum.UsersCount += len(pkg.Users)
			sum.OrdersCount += len(pkg.Orders)
			sum.TutorialsCount += len(pkg.Tutorials)
		}
	}

	// 7. Manifest & README
	if mf, merr := json.MarshalIndent(sum, "", "  "); merr == nil {
		addFile("manifest.json", mf)
	}
	readme := fmt.Sprintf(
		"MBot Full System Backup (v%s %s)\n"+
			"Includes: mbot.db (WAL-safe), .secret.key, SSL certs (tls.crt/tls.key/certs/letsencrypt), assets, MLicense state, and decrypted per-bot JSON exports.\n"+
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
