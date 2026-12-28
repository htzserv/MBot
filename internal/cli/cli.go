package cli

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/htzserv/MBot/internal/db"
	"github.com/htzserv/MBot/internal/netutil"
	"github.com/htzserv/MBot/internal/updater"
	"github.com/htzserv/MBot/internal/version"
)

const (
	cReset  = "\033[0m"
	cBold   = "\033[1m"
	cCyan   = "\033[36m"
	cGreen  = "\033[32m"
	cYellow = "\033[33m"
	cRed    = "\033[31m"
	cWhite  = "\033[97m"
	cDim    = "\033[2m"
)

// Dispatch checks os.Args[1] for CLI subcommands. Returns true if handled.
func Dispatch(args []string, dataDir string) bool {
	if len(args) == 0 {
		return false
	}
	cmd := strings.ToLower(strings.TrimSpace(args[0]))
	if strings.HasPrefix(cmd, "-") {
		return false
	}
	switch cmd {
	case "menu", "cli":
		RunInteractiveMenu(dataDir)
		return true
	case "status", "report":
		PrintStatusReport(dataDir)
		return true
	case "update":
		RunUpdate(dataDir)
		return true
	case "reset-password", "reset-pass", "passwd":
		RunResetPassword(dataDir, bufio.NewReader(os.Stdin))
		return true
	case "backup":
		RunBackup(dataDir)
		return true
	case "restore":
		bakPath := ""
		if len(args) > 1 {
			bakPath = strings.TrimSpace(args[1])
		}
		RunRestore(dataDir, bakPath, bufio.NewReader(os.Stdin))
		return true
	case "logs":
		RunLogs()
		return true
	case "restart":
		runSystemctl("restart")
		return true
	case "stop":
		runSystemctl("stop")
		return true
	case "start":
		runSystemctl("start")
		return true
	case "install":
		port := "2083"
		if len(args) > 1 && strings.TrimSpace(args[1]) != "" {
			port = strings.TrimSpace(args[1])
		}
		RunInstallService(port, dataDir)
		return true
	case "uninstall", "remove", "purge":
		RunUninstall(dataDir, bufio.NewReader(os.Stdin))
		return true
	case "help":
		PrintHelp()
		return true
	default:
		return false
	}
}

func PrintHelp() {
	fmt.Printf("%s%sMBot v%s — Command Line Interface%s\n\n", cBold, cCyan, version.Current, cReset)
	fmt.Println("Usage:")
	fmt.Println("  mbot                      Open interactive management menu (in terminal)")
	fmt.Println("  mbot menu                 Open interactive management menu (or: mbot-cli)")
	fmt.Println("  mbot serve [flags]        Run web server & Telegram bots in foreground")
	fmt.Println("  mbot status               Show service status, bots, servers & revenue report")
	fmt.Println("  mbot update               Check & install latest GitHub release (SHA-256 + ELF)")
	fmt.Println("  mbot reset-password       Reset SuperAdmin username & password")
	fmt.Println("  mbot install [port]       Install or reconfigure systemd service")
	fmt.Println("  mbot backup               Create complete WAL-safe full backup ZIP in /root/")
	fmt.Println("  mbot restore [file.zip]   Restore a full backup ZIP (DB + key + SSL + assets + port)")
	fmt.Println("  mbot logs                 Show recent systemd service logs")
	fmt.Println("  mbot restart|stop|start   Control mbot.service")
	fmt.Println("  mbot uninstall            Completely remove MBot, service & all data")
}

func promptLine(r *bufio.Reader, label string) string {
	fmt.Print(label)
	line, _ := r.ReadString('\n')
	return strings.TrimSpace(line)
}

func runSystemctl(action string) {
	cmd := exec.Command("systemctl", action, "mbot.service")
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		fmt.Printf("%s[ERR] systemctl %s mbot.service failed: %v%s\n", cRed, action, err, cReset)
	} else {
		fmt.Printf("%s[OK] mbot.service %s completed.%s\n", cGreen, action, cReset)
	}
}

func serviceActiveState() string {
	out, err := exec.Command("systemctl", "is-active", "mbot.service").Output()
	if err != nil {
		return "inactive"
	}
	return strings.TrimSpace(string(out))
}

func PrintStatusReport(dataDir string) {
	svc := serviceActiveState()
	svcCol := cGreen
	if svc != "active" {
		svcCol = cRed
	}
	_, tlsErr := os.Stat(filepath.Join(dataDir, "tls.crt"))
	tlsStr := "HTTP (No SSL)"
	if tlsErr == nil {
		tlsStr = "HTTPS (TLS Active)"
	}

	fmt.Printf("\n%s%s═══ MBot v%s — System Report ═══%s\n", cBold, cCyan, version.Current, cReset)
	fmt.Printf("  Service : %s%s%s | Mode: %s | Data: %s\n", svcCol, svc, cReset, tlsStr, dataDir)

	store, err := db.Open(dataDir)
	if err != nil {
		fmt.Printf("  %sDatabase unavailable: %v%s\n\n", cRed, err, cReset)
		return
	}
	defer store.Close()

	bots, _ := store.ListBots(false)
	fmt.Printf("  Bots    : %d instance(s)\n", len(bots))
	for _, b := range bots {
		ds := store.GetDashboardStats(b.ID)
		tag := "Sub-Bot"
		if b.IsMaster {
			tag = "Master"
		}
		fmt.Printf("   - [#%d %s] %s (@%s) | Servers: %d/%d | Users: %d | Active Orders: %d | Revenue: %d T\n",
			b.ID, tag, b.Name, b.BotUsername, ds.ServersOnline, ds.ServersTotal, ds.UsersTotal, ds.OrdersActive, ds.RevenueIRR)
	}
	fmt.Println()
}

func RunUpdate(dataDir string) {
	store, err := db.Open(dataDir)
	if err != nil {
		fmt.Printf("%s[ERR] cannot open DB: %v%s\n", cRed, err, cReset)
		return
	}
	st := store.GetBotSettings(store.GetDefaultBotID())
	store.Close()

	px := ""
	if st.UseProxyGitHub && netutil.IsProxyReachable(st.SocksProxy) {
		px = st.SocksProxy
	}
	fmt.Printf("%sChecking latest GitHub release (%s)...%s\n", cCyan, st.UpdaterRepo, cReset)
	rel := updater.CheckGitHub(st.UpdaterRepo, st.UpdaterToken, px)
	if rel.Error != "" {
		fmt.Printf("%s[ERR] %s%s\n", cRed, rel.Error, cReset)
		return
	}
	fmt.Printf("  Current : v%s (linux/%s)\n  Latest  : %s\n", rel.CurrentVersion, rel.Arch, rel.LatestTag)
	if rel.DownloadURL == "" {
		fmt.Printf("%s[ERR] No matching binary asset found for linux/%s%s\n", cRed, rel.Arch, cReset)
		return
	}
	if !rel.Available {
		fmt.Printf("%sYou are already on the latest version.%s\n", cGreen, cReset)
		return
	}
	fmt.Printf("%sDownloading & verifying %s ...%s\n", cYellow, rel.LatestTag, cReset)
	if err := updater.InstallFromGitHub(rel.DownloadURL, rel.SHA256URL, st.UpdaterToken, px); err != nil {
		fmt.Printf("%s[ERR] Update failed: %v%s\n", cRed, err, cReset)
		return
	}
	fmt.Printf("%s[OK] Binary updated! Restarting mbot.service...%s\n", cGreen, cReset)
	runSystemctl("restart")
}

func RunResetPassword(dataDir string, r *bufio.Reader) {
	store, err := db.Open(dataDir)
	if err != nil {
		fmt.Printf("%s[ERR] cannot open DB: %v%s\n", cRed, err, cReset)
		return
	}
	defer store.Close()

	user := promptLine(r, "New SuperAdmin Username (default: admin): ")
	if user == "" {
		user = "admin"
	}
	pass := promptLine(r, "New SuperAdmin Password (min 6 chars): ")
	if len(pass) < 6 {
		fmt.Printf("%s[ERR] Password must be at least 6 characters.%s\n", cRed, cReset)
		return
	}
	if err := store.ResetSuperAdminCredentialsCLI(user, pass); err != nil {
		fmt.Printf("%s[ERR] %v%s\n", cRed, err, cReset)
		return
	}
	fmt.Printf("%s[OK] SuperAdmin credentials updated (%s). All previous sessions revoked.%s\n", cGreen, user, cReset)
}

func RunQuickConfig(dataDir string, r *bufio.Reader) {
	store, err := db.Open(dataDir)
	if err != nil {
		fmt.Printf("%s[ERR] cannot open DB: %v%s\n", cRed, err, cReset)
		return
	}
	defer store.Close()

	botID := store.GetDefaultBotID()
	st := store.GetBotSettings(botID)
	fmt.Printf("\n%sQuick Master Bot Settings (leave blank to keep current):%s\n", cCyan, cReset)
	if tok := promptLine(r, "  Master Bot Token: "); tok != "" {
		st.BotToken = tok
		st.BotEnabled = true
	}
	if px := promptLine(r, fmt.Sprintf("  SOCKS5 Proxy [%s]: ", st.SocksProxy)); px != "" {
		st.SocksProxy = px
	}
	if pub := promptLine(r, fmt.Sprintf("  Public URL [%s]: ", st.PublicURL)); pub != "" {
		st.PublicURL = strings.TrimRight(pub, "/")
	}
	if err := store.SaveBotSettings(botID, st); err != nil {
		fmt.Printf("%s[ERR] %v%s\n", cRed, err, cReset)
		return
	}
	if tgStr := promptLine(r, "  SuperAdmin Recovery Telegram ID (optional): "); tgStr != "" {
		if tid, perr := strconv.ParseInt(tgStr, 10, 64); perr == nil && tid > 0 {
			if adms, _ := store.ListWebAdmins(); len(adms) > 0 {
				recEmail := ""
				if full, ferr := store.GetAdminRecoveryInfo(adms[0].Username); ferr == nil {
					recEmail = full.RecoveryEmail
				}
				_ = store.UpdateAdminRecovery(adms[0].Username, recEmail, tid, "", "", "", "")
			}
		}
	}
	fmt.Printf("%s[OK] Settings saved. Restarting service to apply...%s\n", cGreen, cReset)
	runSystemctl("restart")
}

func RunInstallService(port, dataDir string) {
	port = strings.TrimSpace(port)
	pNum, perr := strconv.Atoi(port)
	if perr != nil || pNum < 1 || pNum > 65535 {
		fmt.Printf("%s[ERR] Invalid port %q (must be 1..65535).%s\n", cRed, port, cReset)
		return
	}
	port = strconv.Itoa(pNum)
	exe, err := os.Executable()
	if err != nil {
		exe = "/usr/local/bin/mbot"
	}
	if realExe, rerr := filepath.EvalSymlinks(exe); rerr == nil {
		exe = realExe
	}
	unit := fmt.Sprintf(`[Unit]
Description=MBot — Lightweight Go VPN & Digital Shop Bot + NOC Dashboard
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=%s -port %s -data %s
Restart=always
RestartSec=3
LimitNOFILE=65535

[Install]
WantedBy=multi-user.target
`, exe, port, dataDir)

	if err := os.WriteFile("/etc/systemd/system/mbot.service", []byte(unit), 0644); err != nil {
		fmt.Printf("%s[ERR] Cannot write systemd unit (run as root): %v%s\n", cRed, err, cReset)
		return
	}
	_ = exec.Command("systemctl", "daemon-reload").Run()
	_ = exec.Command("systemctl", "enable", "mbot.service").Run()
	runSystemctl("restart")
	fmt.Printf("%s[OK] MBot service configured on port %s!%s\n", cGreen, port, cReset)
}

func RunBackup(dataDir string) {
	st, err := db.Open(dataDir)
	if err != nil {
		fmt.Printf("%s[ERR] Cannot open data dir %s: %v%s\n", cRed, dataDir, err, cReset)
		return
	}
	defer st.Close()
	zipBytes, sum, err := st.BuildFullBackupZip(version.Current, version.Commit)
	if err != nil {
		fmt.Printf("%s[ERR] Backup build failed: %v%s\n", cRed, err, cReset)
		return
	}
	dst := fmt.Sprintf("/root/mbot-full-backup-%s.zip", time.Now().Format("20060102-150405"))
	if err := os.WriteFile(dst, zipBytes, 0600); err != nil {
		dst = fmt.Sprintf("./mbot-full-backup-%s.zip", time.Now().Format("20060102-150405"))
		if err2 := os.WriteFile(dst, zipBytes, 0600); err2 != nil {
			fmt.Printf("%s[ERR] Backup write failed: %v%s\n", cRed, err2, cReset)
			return
		}
	}
	fmt.Printf("%s[OK] Full backup saved to %s (%d bytes)%s\n", cGreen, dst, len(zipBytes), cReset)
	fmt.Printf("%s     DB + Key=%v | SSL(crt=%v,key=%v,certs=%d,le=%d) | Assets=%d | Bots=%d | Panels=%d | Users=%d | Orders=%d | Tutorials=%d%s\n",
		cDim, sum.HasSecretKey, sum.HasTLSCert, sum.HasTLSKey, sum.CertFiles, sum.LetsEncryptFiles, sum.AssetFiles,
		sum.BotsCount, sum.ServersCount, sum.UsersCount, sum.OrdersCount, sum.TutorialsCount, cReset)
}

func RunRestore(dataDir, bakPath string, r *bufio.Reader) {
	if strings.TrimSpace(bakPath) == "" {
		bakPath = promptLine(r, cWhite+"Path to full backup (.zip): "+cReset)
	}
	bakPath = strings.Trim(strings.TrimSpace(bakPath), `"'`)
	if bakPath == "" {
		fmt.Printf("%s[ERR] Backup file path is required.%s\n", cRed, cReset)
		return
	}
	raw, err := os.ReadFile(bakPath)
	if err != nil {
		fmt.Printf("%s[ERR] Cannot read %s: %v%s\n", cRed, bakPath, err, cReset)
		return
	}
	ins, err := db.InspectFullBackupBytes(raw, filepath.Join(dataDir, ".secret.key"))
	if err != nil {
		fmt.Printf("%s[ERR] Invalid backup: %v%s\n", cRed, err, cReset)
		return
	}
	fmt.Printf("\n%s%s═══ Backup Preview ═══%s\n", cBold, cCyan, cReset)
	fmt.Printf("  Version : %s | Port: %s | SSL: %v (%s)\n", ins.Version, ins.ListenPort, ins.HasSSL, ins.SSLDomain)
	fmt.Printf("  Key OK  : %v (embedded=%v) | Assets: %d | Certs: %d | LE: %d\n", ins.KeyMatchesDB, ins.HasSecretKey, ins.AssetFiles, ins.CertFiles, ins.LetsEncryptFiles)
	fmt.Printf("  Data    : %d admin(s), %d bot(s), %d server(s), %d user(s), %d order(s), %d tutorial(s)\n\n",
		ins.AdminsCount, ins.BotsCount, ins.ServersCount, ins.UsersCount, ins.OrdersCount, ins.TutorialsCount)
	if !ins.KeyMatchesDB {
		fmt.Printf("%s[ERR] Encryption key mismatch — cannot decrypt database. Use the full .zip archive containing .secret.key.%s\n", cRed, cReset)
		return
	}
	confirm := promptLine(r, fmt.Sprintf("%s%sStop mbot.service and restore this backup into %s? [y/N]: %s", cBold, cYellow, dataDir, cReset))
	if !strings.EqualFold(strings.TrimSpace(confirm), "y") && !strings.EqualFold(strings.TrimSpace(confirm), "yes") {
		fmt.Printf("%sRestore cancelled.%s\n", cYellow, cReset)
		return
	}
	res, err := db.ApplyFullBackupToDir(dataDir, raw, func() error {
		fmt.Printf("%sStopping mbot.service...%s\n", cWhite, cReset)
		_ = exec.Command("systemctl", "stop", "mbot.service").Run()
		if curDB := filepath.Join(dataDir, "mbot.db"); func() bool { _, e := os.Stat(curDB); return e == nil }() {
			if st, serr := db.Open(dataDir); serr == nil {
				if snap, rerr := st.ReadConsistentDBBytes(); rerr == nil && len(snap) > 0 {
					_ = os.WriteFile(filepath.Join(dataDir, fmt.Sprintf("mbot-pre-restore-%d.db.bak", time.Now().Unix())), snap, 0600)
				}
				_ = st.Close()
			}
		}
		return nil
	})
	if err != nil {
		fmt.Printf("%s[ERR] Restore failed: %v%s\n", cRed, err, cReset)
		_ = exec.Command("systemctl", "start", "mbot.service").Run()
		return
	}
	fmt.Printf("%s[OK] Restored: %s%s\n", cGreen, strings.Join(res.RestoredParts, " + "), cReset)
	runSystemctl("start")
	fmt.Printf("%s[OK] Dashboard URL: %s%s\n", cGreen, detectDashboardURL(dataDir, detectServerIP()), cReset)
}

func RunUninstall(dataDir string, r *bufio.Reader) bool {
	fmt.Printf("\n%s%s[WARNING] Complete MBot Uninstall%s\n", cBold, cRed, cReset)
	fmt.Printf("%sThis will permanently stop and delete:%s\n", cWhite, cReset)
	fmt.Printf("%s  - systemd service (/etc/systemd/system/mbot.service)%s\n", cWhite, cReset)
	fmt.Printf("%s  - All data, database, keys & certs (%s)%s\n", cWhite, dataDir, cReset)
	fmt.Printf("%s  - Binaries (/usr/local/bin/mbot & /usr/local/bin/mbot-cli)%s\n\n", cWhite, cReset)

	confirm := promptLine(r, fmt.Sprintf("%s%sType YES to permanently delete everything: %s", cBold, cRed, cReset))
	if !strings.EqualFold(strings.TrimSpace(confirm), "yes") {
		fmt.Printf("%sUninstall cancelled.%s\n", cYellow, cReset)
		return false
	}

	fmt.Printf("%sStopping & disabling mbot.service...%s\n", cWhite, cReset)
	_ = exec.Command("systemctl", "stop", "mbot.service").Run()
	_ = exec.Command("systemctl", "disable", "mbot.service").Run()
	_ = os.Remove("/etc/systemd/system/mbot.service")
	_ = exec.Command("systemctl", "daemon-reload").Run()
	_ = exec.Command("systemctl", "reset-failed").Run()

	cleanDir := filepath.Clean(strings.TrimSpace(dataDir))
	blockedDirs := map[string]bool{
		"": true, ".": true, "/": true, "/var": true, "/var/lib": true,
		"/root": true, "/home": true, "/etc": true, "/usr": true, "/bin": true, "/sbin": true,
	}
	if !blockedDirs[cleanDir] && filepath.IsAbs(cleanDir) {
		if err := os.RemoveAll(cleanDir); err != nil {
			fmt.Printf("%s[WARN] Failed to remove %s: %v%s\n", cYellow, cleanDir, err, cReset)
		} else {
			fmt.Printf("%s[OK] Removed data directory: %s%s\n", cGreen, cleanDir, cReset)
		}
	}

	_ = os.Remove("/usr/local/bin/mbot-cli")
	_ = os.Remove("/usr/local/bin/mbot")
	if exe, err := os.Executable(); err == nil {
		if realExe, rerr := filepath.EvalSymlinks(exe); rerr == nil {
			exe = realExe
		}
		if exe != "/usr/local/bin/mbot" && strings.Contains(strings.ToLower(filepath.Base(exe)), "mbot") {
			_ = os.Remove(exe)
		}
	}

	fmt.Printf("\n%s%s[OK] MBot has been completely uninstalled.%s\n", cBold, cGreen, cReset)
	return true
}

func RunLogs() {
	cmd := exec.Command("journalctl", "-u", "mbot.service", "-n", "40", "--no-pager")
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	_ = cmd.Run()
}

func clearScreen() {
	fmt.Print("\033[H\033[2J\033[3J")
}

func detectServerIP() string {
	hc := &http.Client{Timeout: 2 * time.Second}
	for _, u := range []string{"https://api.ipify.org", "https://ifconfig.me/ip"} {
		if resp, err := hc.Get(u); err == nil {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 64))
			resp.Body.Close()
			ip := strings.TrimSpace(string(b))
			if net.ParseIP(ip) != nil {
				return ip
			}
		}
	}
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok && !ipn.IP.IsLoopback() {
				if ip4 := ipn.IP.To4(); ip4 != nil {
					return ip4.String()
				}
			}
		}
	}
	return "127.0.0.1"
}

func detectServicePort() string {
	if envPort := strings.TrimSpace(os.Getenv("MBOT_PORT")); envPort != "" {
		return envPort
	}
	if raw, err := os.ReadFile("/etc/systemd/system/mbot.service"); err == nil {
		for _, ln := range strings.Split(string(raw), "\n") {
			ln = strings.TrimSpace(ln)
			if strings.HasPrefix(ln, "ExecStart=") {
				fields := strings.Fields(strings.TrimPrefix(ln, "ExecStart="))
				for i := 0; i < len(fields)-1; i++ {
					if fields[i] == "-port" || fields[i] == "--port" {
						return strings.TrimSpace(fields[i+1])
					}
				}
			}
		}
	}
	return "2083"
}

func detectDashboardURL(dataDir, ip string) string {
	port := detectServicePort()
	scheme := "http"
	if _, err := os.Stat(filepath.Join(dataDir, "tls.crt")); err == nil {
		scheme = "https"
	}
	if store, err := db.Open(dataDir); err == nil {
		st := store.GetBotSettings(store.GetDefaultBotID())
		store.Close()
		if pub := strings.TrimRight(strings.TrimSpace(st.PublicURL), "/"); pub != "" {
			return pub + "/"
		}
	}
	return fmt.Sprintf("%s://%s:%s/", scheme, ip, port)
}

func RunInteractiveMenu(dataDir string) {
	r := bufio.NewReader(os.Stdin)
	srvIP := detectServerIP()
	for {
		clearScreen()
		svc := serviceActiveState()
		svcCol := cGreen
		if svc != "active" {
			svcCol = cRed
		}
		dashURL := detectDashboardURL(dataDir, srvIP)
		title := fmt.Sprintf("  MBot v%s — Interactive CLI Menu  ", version.Current)
		bar := strings.Repeat("═", len([]rune(title)))
		fmt.Printf("%s%s╔%s╗%s\n", cBold, cWhite, bar, cReset)
		fmt.Printf("%s%s║%s║%s\n", cBold, cWhite, title, cReset)
		fmt.Printf("%s%s╚%s╝%s\n", cBold, cWhite, bar, cReset)
		fmt.Printf("%s  Version   : v%s | Service: %s%s%s\n", cWhite, version.Current, svcCol, svc, cReset)
		fmt.Printf("%s  Server IP : %s%s\n", cWhite, srvIP, cReset)
		fmt.Printf("%s  Dashboard : %s%s\n", cWhite, dashURL, cReset)
		fmt.Printf("%s  Data Dir  : %s%s\n\n", cWhite, dataDir, cReset)
		fmt.Printf("%s  1) Status & Full Report%s\n", cWhite, cReset)
		fmt.Printf("%s  2) Install / Change Port%s\n", cWhite, cReset)
		fmt.Printf("%s  3) Update from GitHub%s\n", cWhite, cReset)
		fmt.Printf("%s  4) Reset Admin Username & Password%s\n", cWhite, cReset)
		fmt.Printf("%s  5) Quick Settings%s\n", cWhite, cReset)
		fmt.Printf("%s  6) View Service Logs%s\n", cWhite, cReset)
		fmt.Printf("%s  7) Backup Database Now (.zip)%s\n", cWhite, cReset)
		fmt.Printf("%s  8) Restore Full Backup (.zip)%s\n", cYellow, cReset)
		fmt.Printf("%s  9) Restart Service%s\n", cWhite, cReset)
		fmt.Printf("%s 10) Stop Service%s\n", cWhite, cReset)
		fmt.Printf("%s 11) Start Service%s\n", cWhite, cReset)
		fmt.Printf("%s 12) Uninstall MBot (Remove Everything)%s\n", cRed, cReset)
		fmt.Printf("%s  0) Exit%s\n\n", cWhite, cReset)

		choice := promptLine(r, fmt.Sprintf("%s%sSelect [0-12]: %s", cBold, cWhite, cReset))
		switch choice {
		case "1":
			PrintStatusReport(dataDir)
		case "2":
			port := promptLine(r, cWhite+"Enter panel port [2083]: "+cReset)
			if port == "" {
				port = "2083"
			}
			RunInstallService(port, dataDir)
		case "3":
			RunUpdate(dataDir)
		case "4":
			RunResetPassword(dataDir, r)
		case "5":
			RunQuickConfig(dataDir, r)
		case "6":
			RunLogs()
		case "7":
			RunBackup(dataDir)
		case "8":
			RunRestore(dataDir, "", r)
		case "9":
			runSystemctl("restart")
		case "10":
			runSystemctl("stop")
		case "11":
			runSystemctl("start")
		case "12":
			if RunUninstall(dataDir, r) {
				return
			}
		case "0", "q", "exit":
			clearScreen()
			return
		default:
			fmt.Printf("%sInvalid option.%s\n", cYellow, cReset)
		}
		promptLine(r, fmt.Sprintf("\n%sPress Enter to return to menu...%s", cWhite, cReset))
	}
}
