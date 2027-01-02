package b2

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/restic/restic/internal/backend/test"
	"github.com/restic/restic/internal/options"
)

var configTests = []test.ConfigTestData[Config]{
	{S: "b2:bucketname", Cfg: Config{
		Bucket:      "bucketname",
		Prefix:      "",
		Connections: 5,
	}},
	{S: "b2:bucketname:", Cfg: Config{
		Bucket:      "bucketname",
		Prefix:      "",
		Connections: 5,
	}},
	{S: "b2:bucketname:/prefix/directory", Cfg: Config{
		Bucket:      "bucketname",
		Prefix:      "prefix/directory",
		Connections: 5,
	}},
	{S: "b2:foobar", Cfg: Config{
		Bucket:      "foobar",
		Prefix:      "",
		Connections: 5,
	}},
	{S: "b2:foobar:", Cfg: Config{
		Bucket:      "foobar",
		Prefix:      "",
		Connections: 5,
	}},
	{S: "b2:foobar:/", Cfg: Config{
		Bucket:      "foobar",
		Prefix:      "",
		Connections: 5,
	}},
}

func TestParseConfig(t *testing.T) {
	test.ParseConfigTester(t, ParseConfig, configTests)
}

var invalidConfigTests = []struct {
	s   string
	err string
}{
	{
		"b2",
		"invalid format, want: b2:bucket-name[:path]",
	},
	{
		"b2:",
		"bucket name not found",
	},
	{
		"b2:bucket_name",
		"bucket name contains invalid characters, allowed are: a-z, 0-9, dash (-)",
	},
	{
		"b2:bucketname/prefix/directory/",
		"bucket name contains invalid characters, allowed are: a-z, 0-9, dash (-)",
	},
}

func TestInvalidConfig(t *testing.T) {
	for _, test := range invalidConfigTests {
		t.Run("", func(t *testing.T) {
			cfg, err := ParseConfig(test.s)
			if err == nil {
				t.Fatalf("expected error not found for invalid config: %v, cfg is:\n%#v", test.s, cfg)
			}

			if err.Error() != test.err {
				t.Fatalf("unexpected error found, want:\n  %v\ngot:\n  %v", test.err, err.Error())
			}
		})
	}
}

func TestApplyEnvironmentKeyFile(t *testing.T) {
	t.Setenv("RESTIC_TEST_B2_ACCOUNT_ID", "id-from-env")
	t.Setenv("RESTIC_TEST_B2_ACCOUNT_KEY", "")
	t.Setenv("RESTIC_TEST_B2_ACCOUNT_KEY_FILE", "/tmp/b2-key")

	cfg := NewConfig()
	cfg.ApplyEnvironment("RESTIC_TEST_")

	if cfg.AccountID != "id-from-env" {
		t.Fatalf("AccountID = %q, want %q", cfg.AccountID, "id-from-env")
	}
	if cfg.Key.String() != "" {
		t.Fatalf("Key = %q, want empty", cfg.Key.String())
	}
	if cfg.KeyFile != "/tmp/b2-key" {
		t.Fatalf("KeyFile = %q, want %q", cfg.KeyFile, "/tmp/b2-key")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestNewClientKeyFile(t *testing.T) {
	t.Run("reads key from file and trims whitespace", func(t *testing.T) {
		keyPath := filepath.Join(t.TempDir(), "b2-key")
		// Include UTF-8 BOM and trailing newline to verify textfile.Read + TrimSpace behavior.
		content := append([]byte{0xef, 0xbb, 0xbf}, []byte("secret-app-key\n")...)
		if err := os.WriteFile(keyPath, content, 0o600); err != nil {
			t.Fatal(err)
		}

		cfg := NewConfig()
		cfg.AccountID = "my-account-id"
		cfg.KeyFile = keyPath

		var gotAuth string
		rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
			gotAuth = req.Header.Get("Authorization")
			return &http.Response{
				StatusCode: http.StatusUnauthorized,
				Request:    req,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(`{"code":"unauthorized","message":"test","status":401}`)),
			}, nil
		})

		_, err := newClient(context.Background(), cfg, rt)
		if err == nil || !strings.Contains(err.Error(), "b2.NewClient") {
			t.Fatalf("err = %v, want b2.NewClient error", err)
		}
		wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("my-account-id:secret-app-key"))
		if gotAuth != wantAuth {
			t.Fatalf("Authorization = %q, want %q", gotAuth, wantAuth)
		}
	})

	t.Run("errors when both key and key file are set", func(t *testing.T) {
		cfg := NewConfig()
		cfg.AccountID = "my-account-id"
		cfg.Key = options.NewSecretString("inline-key")
		cfg.KeyFile = "/tmp/some-key-file"

		_, err := newClient(context.Background(), cfg, http.DefaultTransport)
		if err == nil || !strings.Contains(err.Error(), "B2_ACCOUNT_KEY_FILE") {
			t.Fatalf("err = %v, want error mentioning B2_ACCOUNT_KEY_FILE", err)
		}
	})

	t.Run("errors when key file does not exist", func(t *testing.T) {
		cfg := NewConfig()
		cfg.AccountID = "my-account-id"
		cfg.KeyFile = filepath.Join(t.TempDir(), "missing")

		_, err := newClient(context.Background(), cfg, http.DefaultTransport)
		if err == nil || !strings.Contains(err.Error(), "unable to read B2 account key file") {
			t.Fatalf("err = %v, want read error", err)
		}
	})

	t.Run("errors when key file is empty", func(t *testing.T) {
		keyPath := filepath.Join(t.TempDir(), "empty-key")
		if err := os.WriteFile(keyPath, []byte("  \n"), 0o600); err != nil {
			t.Fatal(err)
		}

		cfg := NewConfig()
		cfg.AccountID = "my-account-id"
		cfg.KeyFile = keyPath

		_, err := newClient(context.Background(), cfg, http.DefaultTransport)
		if err == nil || !strings.Contains(err.Error(), "is empty") {
			t.Fatalf("err = %v, want empty key file error", err)
		}
	})

	t.Run("errors when neither key nor key file is set", func(t *testing.T) {
		cfg := NewConfig()
		cfg.AccountID = "my-account-id"

		_, err := newClient(context.Background(), cfg, http.DefaultTransport)
		if err == nil || !strings.Contains(err.Error(), "B2_ACCOUNT_KEY_FILE") {
			t.Fatalf("err = %v, want error mentioning B2_ACCOUNT_KEY and B2_ACCOUNT_KEY_FILE", err)
		}
	})
}
