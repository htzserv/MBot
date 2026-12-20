package updater

import "testing"

func TestSelectReleaseAssetsPairsMatchingSHA256(t *testing.T) {
	assets := []releaseAsset{
		{Name: "mbot-linux-arm64", BrowserDownloadURL: "https://github.com/htzserv/MBot/releases/download/v0.1.2/mbot-linux-arm64"},
		{Name: "mbot-linux-arm64.sha256", BrowserDownloadURL: "https://github.com/htzserv/MBot/releases/download/v0.1.2/mbot-linux-arm64.sha256"},
		{Name: "mbot-linux-arm64.zip", BrowserDownloadURL: "https://github.com/htzserv/MBot/releases/download/v0.1.2/mbot-linux-arm64.zip"},
		{Name: "mbot-linux-arm64.zip.sha256", BrowserDownloadURL: "https://github.com/htzserv/MBot/releases/download/v0.1.2/mbot-linux-arm64.zip.sha256"},
	}
	dl, sha := selectReleaseAssets(assets, "arm64")
	if dl != assets[0].BrowserDownloadURL || sha != assets[1].BrowserDownloadURL {
		t.Fatalf("expected raw binary + raw sha256, got dl=%q sha=%q", dl, sha)
	}

	zipOnly := assets[2:]
	dl2, sha2 := selectReleaseAssets(zipOnly, "arm64")
	if dl2 != assets[2].BrowserDownloadURL || sha2 != assets[3].BrowserDownloadURL {
		t.Fatalf("expected zip + zip sha256, got dl=%q sha=%q", dl2, sha2)
	}
}

func TestCompareSemverFourPart(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"0.6.5.0", "0.6.4", 1},
		{"0.6.5.1", "0.6.5.0", 1},
		{"0.6.5.10", "0.6.5.9", 1},
		{"0.6.5.0", "0.6.5", 0},
		{"v0.6.4.9", "v0.6.5.0", -1},
		{"1.0.0.0", "0.9.9.9", 1},
	}
	for _, tc := range cases {
		if got := compareSemver(tc.a, tc.b); got != tc.want {
			t.Fatalf("compareSemver(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestCommitBasedUpdateDetection(t *testing.T) {
	body := "<!-- mbot-commit: 9ab08f0abcdef1234567890abcdef1234567890a -->\nRelease notes"
	got := extractCommitMarker(body)
	if got != "9ab08f0abcdef1234567890abcdef1234567890a" {
		t.Fatalf("unexpected commit marker: %q", got)
	}
	if !commitsEqual("9ab08f0", got) {
		t.Fatal("expected short commit prefix to match full SHA")
	}
	if avail, by := isUpdateAvailable("9ab08f0", got, "0.7.2.16", "0.7.2.16"); avail || by != "commit" {
		t.Fatalf("expected up-to-date on same commit, got avail=%v by=%s", avail, by)
	}
	if avail, by := isUpdateAvailable("ba2c9ed", got, "0.7.2.16", "0.7.2.16"); !avail || by != "commit" {
		t.Fatalf("expected update on different commit with SAME version number, got avail=%v by=%s", avail, by)
	}
	if avail, by := isUpdateAvailable("", got, "0.7.2.16", "0.7.2.16"); !avail || by != "commit" {
		t.Fatalf("expected legacy binary without commit to update, got avail=%v by=%s", avail, by)
	}
	if avail, by := isUpdateAvailable("", "", "0.7.2.15", "0.7.2.16"); !avail || by != "version" {
		t.Fatalf("expected fallback semver update, got avail=%v by=%s", avail, by)
	}
}
