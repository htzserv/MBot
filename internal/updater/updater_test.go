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
