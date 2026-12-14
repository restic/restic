package b2_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/restic/restic/internal/backend"
	"github.com/restic/restic/internal/backend/b2"
	"github.com/restic/restic/internal/backend/retry"
	"github.com/restic/restic/internal/backend/test"
	"github.com/restic/restic/internal/options"

	rtest "github.com/restic/restic/internal/test"
)

func newB2TestSuite() *test.Suite[b2.Config] {
	return &test.Suite[b2.Config]{
		// do not use excessive data
		MinimalData: true,

		// wait for at most 10 seconds for removed files to disappear
		WaitForDelayedRemoval: 10 * time.Second,

		// NewConfig returns a config for a new temporary backend that will be used in tests.
		NewConfig: func() (*b2.Config, error) {
			cfg, err := b2.ParseConfig(os.Getenv("RESTIC_TEST_B2_REPOSITORY"))
			if err != nil {
				return nil, err
			}

			cfg.ApplyEnvironment("RESTIC_TEST_")
			cfg.Prefix = fmt.Sprintf("test-%d", time.Now().UnixNano())
			return cfg, nil
		},

		Factory: b2.NewFactory(),
	}
}

func testVars(t testing.TB) {
	vars := []string{
		"RESTIC_TEST_B2_ACCOUNT_ID",
		"RESTIC_TEST_B2_ACCOUNT_KEY",
		"RESTIC_TEST_B2_REPOSITORY",
	}

	for _, v := range vars {
		if os.Getenv(v) == "" {
			t.Skipf("environment variable %v not set", v)
			return
		}
	}
}

func TestBackendB2(t *testing.T) {
	defer func() {
		if t.Skipped() {
			rtest.SkipDisallowed(t, "restic/backend/b2.TestBackendB2")
		}
	}()

	testVars(t)
	newB2TestSuite().RunTests(t)
}

func BenchmarkBackendb2(t *testing.B) {
	testVars(t)
	newB2TestSuite().RunBenchmarks(t)
}

// fakeB2UploadTransport answers the B2 API calls required to open a backend and
// upload a file. Uploads are rejected with the configured error response.
type fakeB2UploadTransport struct {
	status  int
	msgCode string
	uploads int
}

func (tr *fakeB2UploadTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	switch req.Header.Get("X-Blazer-Method") {
	case "b2_authorize_account":
		return fakeB2Response(req, http.StatusOK, map[string]any{
			"accountId":          "account-id",
			"authorizationToken": "test-auth",
			"apiInfo": map[string]any{
				"storageApi": map[string]any{
					"apiUrl":                  "https://api.example.com",
					"downloadUrl":             "https://download.example.com",
					"s3ApiUrl":                "https://s3.example.com",
					"absoluteMinimumPartSize": 5000000,
					"recommendedPartSize":     10000000,
				},
			},
		})
	case "b2_list_buckets":
		return fakeB2Response(req, http.StatusOK, map[string]any{"buckets": []any{
			map[string]any{
				"bucketId":       "bucket-id",
				"bucketName":     "test-bucket",
				"bucketType":     "private",
				"bucketInfo":     map[string]any{},
				"lifecycleRules": []any{},
				"revision":       1,
			},
		}})
	case "b2_get_upload_url":
		return fakeB2Response(req, http.StatusOK, map[string]any{
			"bucketId":           "bucket-id",
			"uploadUrl":          "https://upload.example.com/b2api/v3/b2_upload_file/bucket-id",
			"authorizationToken": "test-upload-auth",
		})
	case "b2_upload_file":
		tr.uploads++
		return fakeB2Response(req, tr.status, map[string]any{
			"status":  tr.status,
			"code":    tr.msgCode,
			"message": "Cannot upload files, storage cap exceeded. See the Caps & Alerts page to increase your cap.",
		})
	}

	return nil, fmt.Errorf("unexpected B2 request %v", req.Header.Get("X-Blazer-Method"))
}

func fakeB2Response(req *http.Request, status int, body any) (*http.Response, error) {
	buf, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}

	return &http.Response{
		StatusCode: status,
		Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(buf)),
		Request:    req,
	}, nil
}

func openFakeB2Backend(t *testing.T, status int, msgCode string) (backend.Backend, *fakeB2UploadTransport) {
	tr := &fakeB2UploadTransport{status: status, msgCode: msgCode}

	cfg := b2.NewConfig()
	cfg.AccountID = "account-id"
	cfg.Key = options.NewSecretString("account-key")
	cfg.Bucket = "test-bucket"

	be, err := b2.Open(context.TODO(), cfg, tr, nil)
	rtest.OK(t, err)
	return be, tr
}

func saveTestFile(t *testing.T, be backend.Backend) error {
	return be.Save(context.TODO(), backend.Handle{Type: backend.LockFile, Name: "b077a40d1d"}, backend.NewByteReader([]byte("test"), nil))
}

func TestBackendB2IsPermanentErrorStorageCapExceeded(t *testing.T) {
	tests := []struct {
		name      string
		status    int
		msgCode   string
		permanent bool
	}{
		{
			name:      "storage cap exceeded",
			status:    http.StatusForbidden,
			msgCode:   "storage_cap_exceeded",
			permanent: true,
		},
		{
			name:      "other forbidden",
			status:    http.StatusForbidden,
			msgCode:   "cannot_upload_files",
			permanent: false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			be, tr := openFakeB2Backend(t, test.status, test.msgCode)

			err := saveTestFile(t, be)
			rtest.Assert(t, err != nil, "expected save to fail")
			rtest.Equals(t, test.permanent, be.IsPermanentError(err))
			rtest.Equals(t, 1, tr.uploads)
		})
	}
}

func TestBackendB2StorageCapExceededStopsRetries(t *testing.T) {
	be, tr := openFakeB2Backend(t, http.StatusForbidden, "storage_cap_exceeded")

	retry.TestFastRetries(t)
	retryBackend := retry.New(be, time.Second, nil, nil)

	err := saveTestFile(t, retryBackend)
	rtest.Assert(t, err != nil, "expected save to fail")
	rtest.Equals(t, 1, tr.uploads, "permanent error must not be retried")
}
