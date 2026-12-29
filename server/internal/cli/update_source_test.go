package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
)

func TestReleaseSourceDefaultsToGitHub(t *testing.T) {
	t.Setenv(releaseAPIBaseURLEnv, "")
	t.Setenv(releaseDownloadBaseURLEnv, "")

	if got := releaseAPIBaseURL(); got != defaultReleaseAPIBaseURL {
		t.Fatalf("release API base URL = %q, want %q", got, defaultReleaseAPIBaseURL)
	}
	if got := releaseAssetDownloadURL("archive.tar.gz", "v1.2.3", "https://github.example/archive.tar.gz"); got != "https://github.example/archive.tar.gz" {
		t.Fatalf("fallback download URL = %q", got)
	}
}

func TestReleaseSourceOverridesGitHub(t *testing.T) {
	t.Setenv(releaseAPIBaseURLEnv, "https://mirror.example/api/")
	t.Setenv(releaseDownloadBaseURLEnv, "https://mirror.example/releases/")

	if got := releaseAPIBaseURL(); got != "https://mirror.example/api" {
		t.Fatalf("release API base URL = %q", got)
	}
	if got := releaseAssetDownloadURL("multica-cli-1.2.3-linux-amd64.tar.gz", "v1.2.3", "https://github.example/archive.tar.gz"); got != "https://mirror.example/releases/v1.2.3/multica-cli-1.2.3-linux-amd64.tar.gz" {
		t.Fatalf("mirror download URL = %q", got)
	}
}

func TestFetchLatestReleaseUsesConfiguredAPI(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/multica-ai/multica/releases/latest" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(GitHubRelease{TagName: "v9.8.7"})
	}))
	defer server.Close()
	t.Setenv(releaseAPIBaseURLEnv, server.URL)

	got, err := FetchLatestRelease()
	if err != nil {
		t.Fatalf("FetchLatestRelease() error = %v", err)
	}
	if got.TagName != "v9.8.7" {
		t.Fatalf("release tag = %q, want v9.8.7", got.TagName)
	}
}

func TestPublicForkReleaseUpdate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("public fork releases target macOS and Linux")
	}
	const tag = "v0.17.3-20261228-1500"
	const path = "/repos/cheese-work/re-multica/releases/"
	binary := launchable(tag)
	archive := mirrorTarGz(t, binary)
	asset := releaseAssetCandidates(tag, runtime.GOOS, runtime.GOARCH)[0]

	exe := withTargetExecutable(t)
	originalRepo := releaseRepository
	t.Cleanup(func() { releaseRepository = originalRepo })
	releaseRepository = "cheese-work/re-multica"

	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	t.Setenv(releaseAPIBaseURLEnv, srv.URL)
	t.Setenv(releaseDownloadBaseURLEnv, "")
	metadata := GitHubRelease{TagName: tag, Assets: []GitHubReleaseAsset{
		{Name: asset, BrowserDownloadURL: srv.URL + "/archive"},
		{Name: ChecksumManifestName, BrowserDownloadURL: srv.URL + "/checksums"},
	}}
	serveRelease := func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(metadata)
	}
	mux.HandleFunc(path+"latest", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(GitHubRelease{TagName: "deploy-123"})
	})
	mux.HandleFunc(strings.TrimSuffix(path, "/"), func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]GitHubRelease{
			{TagName: "deploy-123"},
			{TagName: "v0.17.4-20261228-1600", Assets: metadata.Assets[:1]},
			metadata,
		})
	})
	mux.HandleFunc(path+"tags/"+tag, serveRelease)
	mux.HandleFunc("/checksums", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(sha256Hex(archive) + "  " + asset + "\n"))
	})
	mux.HandleFunc("/archive", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(archive)
	})

	release, err := FetchLatestRelease()
	if err != nil || release.TagName != tag {
		t.Fatalf("latest fork release = %v, err = %v", release, err)
	}
	if _, err := UpdateViaDownload(release.TagName); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, exe); got != string(binary) {
		t.Fatalf("installed binary = %q", got)
	}
	if _, err := UpdateViaDownload("v0.17.4"); err == nil || !strings.Contains(err.Error(), "invalid fork CLI release tag") {
		t.Fatalf("unstamped release error = %v", err)
	}
}
