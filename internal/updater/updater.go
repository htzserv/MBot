package updater

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/htzserv/MBot/internal/netutil"
	"github.com/htzserv/MBot/internal/version"
)

var (
	validGHRepoRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	updateMu      sync.Mutex
)

// IsValidRepo validates a GitHub "owner/repo" slug without path traversal or query injection.
func IsValidRepo(repo string) bool {
	repo = strings.TrimSpace(repo)
	return validGHRepoRe.MatchString(repo) && !strings.Contains(repo, "..")
}

type ReleaseInfo struct {
	CurrentVersion     string `json:"current_version"`
	CurrentCommit      string `json:"current_commit"`
	CurrentShortCommit string `json:"current_short_commit"`
	Arch               string `json:"arch"`
	Repo               string `json:"repo"`
	Available          bool   `json:"available"`
	UpdateBy           string `json:"update_by"` // "commit" | "version"
	LatestTag          string `json:"latest_tag"`
	LatestVersion      string `json:"latest_version"`
	LatestCommit       string `json:"latest_commit"`
	LatestShortCommit  string `json:"latest_short_commit"`
	PublishedAt        string `json:"published_at"`
	Notes              string `json:"notes"`
	DownloadURL        string `json:"download_url"`
	SHA256URL          string `json:"sha256_url"`
	ViaProxy           bool   `json:"via_proxy"`
	Error              string `json:"error,omitempty"`
}

var (
	commitMarkerRe = regexp.MustCompile(`(?i)<!--\s*mbot-commit:\s*([0-9a-f]{7,40})\s*-->`)
	hexSHARe       = regexp.MustCompile(`(?i)^[0-9a-f]{40}$`)
)

func shortSHA(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 7 {
		return s[:7]
	}
	return s
}

func extractCommitMarker(body string) string {
	m := commitMarkerRe.FindStringSubmatch(body)
	if len(m) == 2 {
		return strings.ToLower(strings.TrimSpace(m[1]))
	}
	return ""
}

func commitsEqual(a, b string) bool {
	a = strings.ToLower(strings.TrimSpace(a))
	b = strings.ToLower(strings.TrimSpace(b))
	if len(a) < 7 || len(b) < 7 {
		return false
	}
	return a == b || strings.HasPrefix(a, b) || strings.HasPrefix(b, a)
}

// isUpdateAvailable prefers exact commit SHA comparison so every pushed commit triggers an update
// without needing to bump VERSION manually. Falls back to semver only when release commit metadata is absent.
func isUpdateAvailable(curCommit, latCommit, curVer, latVer string) (bool, string) {
	curCommit = strings.TrimSpace(curCommit)
	latCommit = strings.TrimSpace(latCommit)
	if latCommit != "" {
		if curCommit != "" {
			return !commitsEqual(curCommit, latCommit), "commit"
		}
		// Legacy binary without embedded Commit: offer upgrade unless remote version is strictly older.
		return compareSemver(latVer, curVer) >= 0, "commit"
	}
	return compareSemver(latVer, curVer) > 0, "version"
}

type releaseAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

// selectReleaseAssets strictly pairs the chosen binary/zip with its exact matching .sha256 file.
func selectReleaseAssets(assets []releaseAsset, arch string) (dlURL, shaURL string) {
	wantBin := "mbot-linux-" + arch
	var binURL, binSHA, zipURL, zipSHA string
	for _, a := range assets {
		switch strings.ToLower(strings.TrimSpace(a.Name)) {
		case wantBin:
			binURL = a.BrowserDownloadURL
		case wantBin + ".sha256":
			binSHA = a.BrowserDownloadURL
		case wantBin + ".zip":
			zipURL = a.BrowserDownloadURL
		case wantBin + ".zip.sha256":
			zipSHA = a.BrowserDownloadURL
		}
	}
	if binURL != "" {
		return binURL, binSHA
	}
	return zipURL, zipSHA
}

func hostArch() string {
	if runtime.GOARCH == "arm64" {
		return "arm64"
	}
	return "amd64"
}

func wantELFMachine() [2]byte {
	if runtime.GOARCH == "arm64" {
		return [2]byte{0xb7, 0x00} // EM_AARCH64 (183)
	}
	return [2]byte{0x3e, 0x00} // EM_X86_64 (62)
}

func ValidateELFForHost(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	var hdr [20]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		return errors.New("binary file too small or unreadable")
	}
	if !bytes.Equal(hdr[0:4], []byte{0x7f, 'E', 'L', 'F'}) {
		return errors.New("file is not a valid Linux ELF executable")
	}
	// Require 64-bit (EI_CLASS=2), little-endian (EI_DATA=1), and executable/PIE (e_type=2 or 3)
	if hdr[4] != 2 || hdr[5] != 1 {
		return errors.New("unsupported ELF class or endianness (requires 64-bit little-endian Linux ELF)")
	}
	eType := uint16(hdr[16]) | uint16(hdr[17])<<8
	if eType != 2 && eType != 3 {
		return errors.New("file is not an executable ELF binary (ET_EXEC/ET_DYN required)")
	}
	want := wantELFMachine()
	if hdr[18] != want[0] || hdr[19] != want[1] {
		return fmt.Errorf("CPU architecture mismatch: this server requires linux/%s binary", hostArch())
	}
	return nil
}

func compareSemver(a, b string) int {
	pa := strings.Split(strings.TrimLeft(strings.TrimSpace(a), "vV"), ".")
	pb := strings.Split(strings.TrimLeft(strings.TrimSpace(b), "vV"), ".")
	n := len(pa)
	if len(pb) > n {
		n = len(pb)
	}
	for i := 0; i < n; i++ {
		va, vb := 0, 0
		if i < len(pa) {
			va, _ = strconv.Atoi(strings.SplitN(pa[i], "-", 2)[0])
		}
		if i < len(pb) {
			vb, _ = strconv.Atoi(strings.SplitN(pb[i], "-", 2)[0])
		}
		if va > vb {
			return 1
		}
		if va < vb {
			return -1
		}
	}
	return 0
}

// CheckGitHub queries the latest GitHub Release for owner/repo and finds the matching amd64/arm64 asset.
func CheckGitHub(repo, ghToken, socksProxy string) ReleaseInfo {
	info := ReleaseInfo{
		CurrentVersion:     version.Current,
		CurrentCommit:      strings.TrimSpace(version.Commit),
		CurrentShortCommit: version.ShortCommit(),
		Arch:               hostArch(),
		Repo:               repo,
		ViaProxy:           strings.TrimSpace(socksProxy) != "",
	}
	repo = strings.TrimSpace(repo)
	if !IsValidRepo(repo) {
		info.Error = "invalid GitHub repo (expected owner/repo)"
		return info
	}
	hc := netutil.MakeHTTPClient(15*time.Second, socksProxy, false)
	isGitHubHost := func(rawURL string) bool {
		pu, perr := url.Parse(rawURL)
		if perr != nil || !strings.EqualFold(pu.Scheme, "https") {
			return false
		}
		h := strings.ToLower(pu.Hostname())
		return h == "api.github.com" || h == "github.com"
	}
	fetch := func(u string) ([]byte, int, error) {
		req, err := http.NewRequest("GET", u, nil)
		if err != nil {
			return nil, 0, err
		}
		req.Header.Set("User-Agent", "MBot-Updater/"+version.Current)
		req.Header.Set("Accept", "application/vnd.github+json")
		if strings.TrimSpace(ghToken) != "" && isGitHubHost(u) {
			req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(ghToken))
		}
		hcSafe := *hc
		hcSafe.CheckRedirect = func(r *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("too many redirects")
			}
			if !isGitHubHost(r.URL.String()) {
				r.Header.Del("Authorization")
			}
			return nil
		}
		resp, err := hcSafe.Do(req)
		if err != nil {
			return nil, 0, err
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		return b, resp.StatusCode, nil
	}

	raw, code, err := fetch("https://api.github.com/repos/" + repo + "/releases/latest")
	if err != nil {
		info.Error = err.Error()
		return info
	}
	if code != 200 {
		raw, code, err = fetch("https://api.github.com/repos/" + repo + "/releases?per_page=10")
		if err != nil || code != 200 {
			info.Error = fmt.Sprintf("GitHub release check failed (HTTP %d)", code)
			return info
		}
		var arr []json.RawMessage
		if json.Unmarshal(raw, &arr) == nil {
			picked := false
			for _, item := range arr {
				var meta struct {
					Draft      bool `json:"draft"`
					Prerelease bool `json:"prerelease"`
				}
				if json.Unmarshal(item, &meta) == nil && !meta.Draft && !meta.Prerelease {
					raw = item
					picked = true
					break
				}
			}
			if !picked {
				info.Error = "no stable published GitHub release found"
				return info
			}
		}
	}
	var rel struct {
		TagName         string         `json:"tag_name"`
		TargetCommitish string         `json:"target_commitish"`
		PublishedAt     string         `json:"published_at"`
		Body            string         `json:"body"`
		Assets          []releaseAsset `json:"assets"`
	}
	if err := json.Unmarshal(raw, &rel); err != nil || rel.TagName == "" {
		info.Error = "no published GitHub releases found yet"
		return info
	}

	info.DownloadURL, info.SHA256URL = selectReleaseAssets(rel.Assets, hostArch())
	info.LatestTag = rel.TagName
	info.LatestVersion = strings.TrimLeft(rel.TagName, "vV")
	info.PublishedAt = rel.PublishedAt
	if len(rel.Body) > 1000 {
		info.Notes = rel.Body[:1000] + "..."
	} else {
		info.Notes = rel.Body
	}
	latCommit := extractCommitMarker(rel.Body)
	if latCommit == "" {
		for _, a := range rel.Assets {
			if strings.EqualFold(strings.TrimSpace(a.Name), "build-info.json") && strings.HasPrefix(strings.ToLower(a.BrowserDownloadURL), "https://") {
				if biRaw, biCode, biErr := fetch(a.BrowserDownloadURL); biErr == nil && biCode == 200 {
					var bi struct {
						Commit string `json:"commit"`
					}
					if json.Unmarshal(biRaw, &bi) == nil && len(strings.TrimSpace(bi.Commit)) >= 7 {
						latCommit = strings.ToLower(strings.TrimSpace(bi.Commit))
					}
				}
				break
			}
		}
	}
	if latCommit == "" && hexSHARe.MatchString(strings.TrimSpace(rel.TargetCommitish)) {
		latCommit = strings.ToLower(strings.TrimSpace(rel.TargetCommitish))
	}
	info.LatestCommit = latCommit
	info.LatestShortCommit = shortSHA(latCommit)
	info.Available, info.UpdateBy = isUpdateAvailable(info.CurrentCommit, info.LatestCommit, info.CurrentVersion, info.LatestVersion)
	return info
}

// InstallFromGitHub downloads the release binary (verifying SHA256 if available + ELF arch) and atomically replaces the current executable.
func InstallFromGitHub(dlURL, shaURL, ghToken, socksProxy string) error {
	allowedHost := func(rawU string) (string, bool) {
		pu2, err2 := url.Parse(strings.TrimSpace(rawU))
		if err2 != nil || strings.ToLower(pu2.Scheme) != "https" {
			return "", false
		}
		h := strings.ToLower(pu2.Hostname())
		switch h {
		case "github.com", "objects.githubusercontent.com", "release-assets.githubusercontent.com", "api.github.com":
			return h, true
		default:
			return "", false
		}
	}
	if _, okHost := allowedHost(dlURL); !okHost {
		return errors.New("download URL must be an HTTPS GitHub release URL")
	}
	if strings.TrimSpace(shaURL) == "" {
		return errors.New("missing SHA-256 checksum URL for release verification")
	}
	if _, okSHA := allowedHost(shaURL); !okSHA {
		return errors.New("SHA-256 checksum URL must be an HTTPS GitHub release URL")
	}
	hc := netutil.MakeHTTPClient(120*time.Second, socksProxy, false)
	hc.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 6 {
			return errors.New("too many redirects")
		}
		if _, ok := allowedHost(req.URL.String()); !ok {
			return fmt.Errorf("redirect to disallowed host blocked: %s", req.URL.Hostname())
		}
		// Never leak GitHub Authorization token to CDN hosts
		h := strings.ToLower(req.URL.Hostname())
		if h != "github.com" && h != "api.github.com" {
			req.Header.Del("Authorization")
		}
		return nil
	}
	dlTo := func(u string) ([]byte, error) {
		const maxDL = 120 << 20
		req, err := http.NewRequest("GET", u, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", "MBot-Updater/"+version.Current)
		uHost, _ := allowedHost(u)
		if strings.TrimSpace(ghToken) != "" && (uHost == "github.com" || uHost == "api.github.com") {
			req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(ghToken))
		}
		resp, err := hc.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, fmt.Errorf("download HTTP %d", resp.StatusCode)
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, maxDL+1))
		if err != nil {
			return nil, err
		}
		if len(b) > maxDL {
			return nil, fmt.Errorf("downloaded file exceeds %d MB limit", maxDL>>20)
		}
		return b, nil
	}

	data, err := dlTo(dlURL)
	if err != nil {
		return err
	}
	sb, serr := dlTo(shaURL)
	if serr != nil {
		return fmt.Errorf("failed to download SHA-256 checksum: %w", serr)
	}
	fields := strings.Fields(string(sb))
	if len(fields) == 0 || len(fields[0]) != 64 {
		return errors.New("invalid SHA-256 checksum format")
	}
	sum := sha256.Sum256(data)
	if !strings.EqualFold(hex.EncodeToString(sum[:]), fields[0]) {
		return errors.New("SHA-256 verification failed")
	}
	return ApplyUploadedBytes(data)
}

// ApplyUploadedBytes accepts either a raw Linux ELF binary OR a .zip archive containing the mbot binary.
func ApplyUploadedBytes(data []byte) error {
	if len(data) < 1024 {
		return errors.New("uploaded package is too small")
	}
	binBytes := data
	// If ZIP archive, extract the matching ELF binary
	if bytes.HasPrefix(data, []byte{'P', 'K', 0x03, 0x04}) {
		zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return fmt.Errorf("invalid ZIP archive: %w", err)
		}
		wantName := "mbot-linux-" + hostArch()
		var picked *zip.File
		for _, f := range zr.File {
			if f.FileInfo().IsDir() {
				continue
			}
			base := strings.ToLower(filepath.Base(f.Name))
			if base == wantName {
				picked = f
				break
			}
			if base == "mbot" && picked == nil {
				picked = f
			}
		}
		if picked == nil {
			return fmt.Errorf("ZIP archive does not contain %s or mbot binary", wantName)
		}
		rc, err := picked.Open()
		if err != nil {
			return err
		}
		const maxBinSize = 120 << 20
		binBytes, err = io.ReadAll(io.LimitReader(rc, maxBinSize+1))
		rc.Close()
		if err != nil {
			return err
		}
		if len(binBytes) > maxBinSize {
			return fmt.Errorf("binary inside ZIP exceeds %d MB limit", maxBinSize>>20)
		}
	}

	updateMu.Lock()
	defer updateMu.Unlock()

	exePath, err := os.Executable()
	if err != nil {
		return err
	}
	if realExe, rerr := filepath.EvalSymlinks(exePath); rerr == nil {
		exePath = realExe
	}
	dir := filepath.Dir(exePath)
	tf, err := os.CreateTemp(dir, ".mbot-update-*.tmp")
	if err != nil {
		return fmt.Errorf("cannot create update temp file: %w", err)
	}
	tmpPath := tf.Name()
	if _, err := tf.Write(binBytes); err != nil {
		_ = tf.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("cannot write update temp file: %w", err)
	}
	if err := tf.Sync(); err != nil {
		_ = tf.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("cannot fsync update temp file: %w", err)
	}
	_ = tf.Close()
	if err := ValidateELFForHost(tmpPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Chmod(tmpPath, 0755); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	// Smoke-test the new binary on Linux before replacing the live executable
	if runtime.GOOS == "linux" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		out, serr := exec.CommandContext(ctx, tmpPath, "-version").CombinedOutput()
		cancel()
		if serr != nil || !strings.Contains(string(out), "MBot") {
			_ = os.Remove(tmpPath)
			return fmt.Errorf("new binary failed -version smoke test: %v", serr)
		}
	}
	// Keep a rollback copy of the previous binary
	if prevBytes, perr := os.ReadFile(exePath); perr == nil && len(prevBytes) > 0 {
		_ = os.WriteFile(exePath+".bak", prevBytes, 0755)
	}
	if err := os.Rename(tmpPath, exePath); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("atomic binary replace failed: %w", err)
	}
	return nil
}
