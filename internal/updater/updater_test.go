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
