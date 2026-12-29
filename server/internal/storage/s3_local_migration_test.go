package storage

import "testing"

func TestS3PreservesLocalObjectURLs(t *testing.T) {
	t.Setenv("S3_BUCKET", "test-bucket")
	t.Setenv("AWS_ENDPOINT_URL", "https://objects.example.test")
	t.Setenv("CLOUDFRONT_DOMAIN", "")
	t.Setenv("LOCAL_UPLOAD_BASE_URL", "https://api.example.test")
	t.Setenv("S3_PRESERVE_LOCAL_URLS", "true")
	t.Setenv("LOCAL_UPLOAD_DIR", t.TempDir())
	remote := NewS3StorageFromEnv()
	local := NewLocalStorageFromEnv()
	key := "workspaces/abc/123.png"
	want := local.ObjectURL(key)
	if got := remote.ObjectURL(key); got != want {
		t.Errorf("object URL = %q, want %q", got, want)
	}
	for _, raw := range []string{want, "/uploads/" + key, "https://objects.example.test/test-bucket/" + key} {
		if got := remote.KeyFromURL(raw); got != key {
			t.Errorf("KeyFromURL(%q) = %q, want %q", raw, got, key)
		}
	}
	if got := remote.KeyFromURL("https://foreign.example.test/uploads/" + key); got != "123.png" {
		t.Errorf("foreign URL used the local object path: %q", got)
	}
	t.Setenv("S3_PRESERVE_LOCAL_URLS", "")
	if got := NewS3StorageFromEnv().ObjectURL(key); got != "https://objects.example.test/test-bucket/"+key {
		t.Errorf("standard S3 object URL = %q", got)
	}
}
