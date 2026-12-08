package s3

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/restic/restic/internal/backend"
	"github.com/restic/restic/internal/feature"
	"github.com/restic/restic/internal/options"
	rtest "github.com/restic/restic/internal/test"
)

type fakeS3Object struct {
	storageClass  string
	restoreHeader string
	restoreStatus int
	restoreBody   string
}

type fakeS3Server struct {
	mu           sync.Mutex
	objects      map[string]*fakeS3Object
	headCalls    map[string]int
	restoreCalls map[string]int
	restoreXML   map[string]string
}

func newFakeS3Server(objs map[string]*fakeS3Object) (*httptest.Server, *fakeS3Server) {
	f := &fakeS3Server{
		objects:      objs,
		headCalls:    make(map[string]int),
		restoreCalls: make(map[string]int),
		restoreXML:   make(map[string]string),
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimPrefix(r.URL.Path, "/testbucket/")

		f.mu.Lock()
		obj, ok := f.objects[key]
		if !ok {
			f.mu.Unlock()
			w.WriteHeader(http.StatusNotFound)
			return
		}
		// Copy fields under lock so concurrent readers are race-free.
		sc := obj.storageClass
		rh := obj.restoreHeader
		rs := obj.restoreStatus
		rb := obj.restoreBody
		switch r.Method {
		case http.MethodHead:
			f.headCalls[key]++
			f.mu.Unlock()

			w.Header().Set("Last-Modified", "Mon, 19 Aug 2024 12:00:00 GMT")
			w.Header().Set("Content-Length", "1024")
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("ETag", `"d41d8cd98f00b204e9800998ecf8427e"`)
			if sc != "" {
				w.Header().Set("X-Amz-Storage-Class", sc)
			}
			if rh != "" {
				w.Header().Set("X-Amz-Restore", rh)
			}
			w.WriteHeader(http.StatusOK)
		case http.MethodPost:
			if !r.URL.Query().Has("restore") {
				f.mu.Unlock()
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			bodyBytes, _ := io.ReadAll(r.Body)
			f.restoreCalls[key]++
			f.restoreXML[key] = string(bodyBytes)
			f.mu.Unlock()

			if rs == 0 {
				rs = http.StatusAccepted
			}
			if rb != "" {
				w.Header().Set("Content-Type", "application/xml")
			}
			w.WriteHeader(rs)
			if rb != "" {
				_, _ = w.Write([]byte(rb))
			}
		default:
			f.mu.Unlock()
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))

	return srv, f
}

func openTestS3Backend(t *testing.T, srv *httptest.Server, enableRestore bool, restoreTimeout time.Duration) *s3 {
	t.Helper()

	u, err := url.Parse(srv.URL)
	rtest.OK(t, err)

	cfg := NewConfig()
	cfg.Endpoint = u.Host
	cfg.UseHTTP = true
	cfg.Bucket = "testbucket"
	cfg.Region = "us-east-1"
	cfg.BucketLookup = "path"
	cfg.KeyID = "testkey"
	cfg.Secret = options.NewSecretString("testsecret")
	cfg.EnableRestore = enableRestore
	cfg.RestoreDays = 7
	cfg.RestoreTier = "Standard"
	if restoreTimeout > 0 {
		cfg.RestoreTimeout = restoreTimeout
	}

	be, err := open(cfg, srv.Client().Transport)
	rtest.OK(t, err)
	return be
}

func s3ErrorXML(code, message string) string {
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?><Error><Code>%s</Code><Message>%s</Message></Error>`, code, message)
}

func TestS3WarmupStorageClassesAndRestoreStates(t *testing.T) {
	defer feature.TestSetFlag(t, feature.Flag, feature.S3Restore, true)()

	warmExpiry := time.Now().UTC().Add(10 * 24 * time.Hour).Format(http.TimeFormat)
	lukewarmExpiry := time.Now().UTC().Add(2 * 24 * time.Hour).Format(http.TimeFormat)

	tests := []struct {
		name             string
		enableRestore    bool
		obj              fakeS3Object
		wantWarmingUp    bool
		wantHeadCalls    int
		wantRestoreCalls int
		wantErrContains  string
	}{
		{
			name:             "disabled",
			enableRestore:    false,
			obj:              fakeS3Object{storageClass: "DEEP_ARCHIVE"},
			wantWarmingUp:    false,
			wantHeadCalls:    0,
			wantRestoreCalls: 0,
		},
		{
			name:             "deep-archive-cold",
			enableRestore:    true,
			obj:              fakeS3Object{storageClass: "DEEP_ARCHIVE", restoreStatus: http.StatusAccepted},
			wantWarmingUp:    true,
			wantHeadCalls:    1,
			wantRestoreCalls: 1,
		},
		{
			name:             "glacier-cold",
			enableRestore:    true,
			obj:              fakeS3Object{storageClass: "GLACIER", restoreStatus: http.StatusAccepted},
			wantWarmingUp:    true,
			wantHeadCalls:    1,
			wantRestoreCalls: 1,
		},
		{
			name:             "glacier-instant-retrieval-skipped",
			enableRestore:    true,
			obj:              fakeS3Object{storageClass: "GLACIER_IR"},
			wantWarmingUp:    false,
			wantHeadCalls:    1,
			wantRestoreCalls: 0,
		},
		{
			name:             "standard-omitted-header-skipped",
			enableRestore:    true,
			obj:              fakeS3Object{},
			wantWarmingUp:    false,
			wantHeadCalls:    1,
			wantRestoreCalls: 0,
		},
		{
			name:             "standard-explicit-skipped",
			enableRestore:    true,
			obj:              fakeS3Object{storageClass: "STANDARD"},
			wantWarmingUp:    false,
			wantHeadCalls:    1,
			wantRestoreCalls: 0,
		},
		{
			name:             "already-restoring",
			enableRestore:    true,
			obj:              fakeS3Object{storageClass: "DEEP_ARCHIVE", restoreHeader: `ongoing-request="true"`},
			wantWarmingUp:    true,
			wantHeadCalls:    1,
			wantRestoreCalls: 0,
		},
		{
			name:             "already-restored-warm",
			enableRestore:    true,
			obj:              fakeS3Object{storageClass: "DEEP_ARCHIVE", restoreHeader: fmt.Sprintf(`ongoing-request="false", expiry-date="%s"`, warmExpiry)},
			wantWarmingUp:    false,
			wantHeadCalls:    1,
			wantRestoreCalls: 0,
		},
		{
			name:             "already-restored-lukewarm-extends-expiry-without-wait",
			enableRestore:    true,
			obj:              fakeS3Object{storageClass: "DEEP_ARCHIVE", restoreHeader: fmt.Sprintf(`ongoing-request="false", expiry-date="%s"`, lukewarmExpiry), restoreStatus: http.StatusOK},
			wantWarmingUp:    false,
			wantHeadCalls:    1,
			wantRestoreCalls: 1,
		},
		{
			name:          "restore-already-in-progress-409",
			enableRestore: true,
			obj: fakeS3Object{
				storageClass:  "DEEP_ARCHIVE",
				restoreStatus: http.StatusConflict,
				restoreBody:   s3ErrorXML("RestoreAlreadyInProgress", "Object restore is already in progress."),
			},
			wantWarmingUp:    true,
			wantHeadCalls:    1,
			wantRestoreCalls: 1,
		},
		{
			name:          "invalid-object-state-treated-as-warm",
			enableRestore: true,
			obj: fakeS3Object{
				storageClass:  "DEEP_ARCHIVE",
				restoreStatus: http.StatusForbidden,
				restoreBody:   s3ErrorXML("InvalidObjectState", "The operation is not valid for the object's storage class"),
			},
			wantWarmingUp:    false,
			wantHeadCalls:    1,
			wantRestoreCalls: 1,
		},
		{
			name:          "access-denied-propagates-error",
			enableRestore: true,
			obj: fakeS3Object{
				storageClass:  "DEEP_ARCHIVE",
				restoreStatus: http.StatusForbidden,
				restoreBody:   s3ErrorXML("AccessDenied", "Access Denied"),
			},
			wantWarmingUp:    false,
			wantHeadCalls:    1,
			wantRestoreCalls: 1,
			wantErrContains:  "Access Denied",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := backend.Handle{Type: backend.PackFile, Name: "2f36a891c4a60000000000000000000000000000000000000000000000001611"}
			key := "data/2f/" + h.Name
			objCopy := tc.obj

			srv, fake := newFakeS3Server(map[string]*fakeS3Object{key: &objCopy})
			defer srv.Close()

			be := openTestS3Backend(t, srv, tc.enableRestore, time.Minute)
			warming, err := be.Warmup(t.Context(), []backend.Handle{h})

			if tc.wantErrContains != "" {
				rtest.Assert(t, err != nil && strings.Contains(err.Error(), tc.wantErrContains),
					"expected error containing %q, got %v", tc.wantErrContains, err)
			} else {
				rtest.OK(t, err)
			}

			if tc.wantWarmingUp {
				rtest.Equals(t, []backend.Handle{h}, warming)
			} else {
				rtest.Equals(t, 0, len(warming))
			}

			fake.mu.Lock()
			gotHead := fake.headCalls[key]
			gotRestore := fake.restoreCalls[key]
			gotXML := fake.restoreXML[key]
			fake.mu.Unlock()

			rtest.Equals(t, tc.wantHeadCalls, gotHead)
			rtest.Equals(t, tc.wantRestoreCalls, gotRestore)
			if tc.wantRestoreCalls > 0 {
				rtest.Assert(t, strings.Contains(gotXML, "<Days>7</Days>"), "restore request missing Days: %s", gotXML)
				rtest.Assert(t, strings.Contains(gotXML, "<Tier>Standard</Tier>"), "restore request missing Tier: %s", gotXML)
			}
		})
	}
}

func TestS3GetWarmupStatusStorageClassField(t *testing.T) {
	be := &s3{cfg: NewConfig()}

	warmExpiry := time.Now().UTC().Add(10 * 24 * time.Hour)
	lukewarmExpiry := time.Now().UTC().Add(2 * 24 * time.Hour)

	tests := []struct {
		name string
		info minio.ObjectInfo
		want warmupStatus
	}{
		{
			name: "storage-class-field-deep-archive-cold",
			info: minio.ObjectInfo{StorageClass: "DEEP_ARCHIVE"},
			want: warmupStatusCold,
		},
		{
			name: "storage-class-field-glacier-cold",
			info: minio.ObjectInfo{StorageClass: "GLACIER"},
			want: warmupStatusCold,
		},
		{
			name: "storage-class-field-glacier-ir-warm",
			info: minio.ObjectInfo{StorageClass: "GLACIER_IR"},
			want: warmupStatusWarm,
		},
		{
			name: "storage-class-field-standard-warm",
			info: minio.ObjectInfo{StorageClass: "STANDARD"},
			want: warmupStatusWarm,
		},
		{
			name: "metadata-header-deep-archive-cold",
			info: minio.ObjectInfo{Metadata: http.Header{"X-Amz-Storage-Class": {"DEEP_ARCHIVE"}}},
			want: warmupStatusCold,
		},
		{
			name: "storage-class-field-ongoing-restore",
			info: minio.ObjectInfo{
				StorageClass: "DEEP_ARCHIVE",
				Restore:      &minio.RestoreInfo{OngoingRestore: true},
			},
			want: warmupStatusWarmingUp,
		},
		{
			name: "storage-class-field-restored-warm",
			info: minio.ObjectInfo{
				StorageClass: "DEEP_ARCHIVE",
				Restore:      &minio.RestoreInfo{OngoingRestore: false, ExpiryTime: warmExpiry},
			},
			want: warmupStatusWarm,
		},
		{
			name: "storage-class-field-restored-lukewarm",
			info: minio.ObjectInfo{
				StorageClass: "DEEP_ARCHIVE",
				Restore:      &minio.RestoreInfo{OngoingRestore: false, ExpiryTime: lukewarmExpiry},
			},
			want: warmupStatusLukewarm,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rtest.Equals(t, tc.want, be.getWarmupStatus(tc.info))
		})
	}
}

func TestS3WarmupWait(t *testing.T) {
	defer feature.TestSetFlag(t, feature.Flag, feature.S3Restore, true)()

	warmExpiry := time.Now().UTC().Add(10 * 24 * time.Hour).Format(http.TimeFormat)
	lukewarmExpiry := time.Now().UTC().Add(2 * 24 * time.Hour).Format(http.TimeFormat)

	hWarm := backend.Handle{Type: backend.PackFile, Name: "1111111111111111111111111111111111111111111111111111111111111111"}
	hLukewarm := backend.Handle{Type: backend.PackFile, Name: "2222222222222222222222222222222222222222222222222222222222222222"}
	hCold := backend.Handle{Type: backend.PackFile, Name: "3333333333333333333333333333333333333333333333333333333333333333"}
	hOngoing := backend.Handle{Type: backend.PackFile, Name: "4444444444444444444444444444444444444444444444444444444444444444"}

	srv, _ := newFakeS3Server(map[string]*fakeS3Object{
		"data/11/" + hWarm.Name:     {storageClass: "DEEP_ARCHIVE", restoreHeader: fmt.Sprintf(`ongoing-request="false", expiry-date="%s"`, warmExpiry)},
		"data/22/" + hLukewarm.Name: {storageClass: "DEEP_ARCHIVE", restoreHeader: fmt.Sprintf(`ongoing-request="false", expiry-date="%s"`, lukewarmExpiry)},
		"data/33/" + hCold.Name:     {storageClass: "DEEP_ARCHIVE"},
		"data/44/" + hOngoing.Name:  {storageClass: "DEEP_ARCHIVE", restoreHeader: `ongoing-request="true"`},
	})
	defer srv.Close()

	be := openTestS3Backend(t, srv, true, 50*time.Millisecond)

	rtest.OK(t, be.WarmupWait(t.Context(), []backend.Handle{hWarm, hLukewarm}))

	err := be.WarmupWait(t.Context(), []backend.Handle{hCold})
	rtest.Assert(t, err != nil && strings.Contains(err.Error(), "not warming up"),
		"expected cold handle error, got %v", err)

	err = be.WarmupWait(t.Context(), []backend.Handle{hOngoing})
	rtest.Assert(t, err == context.DeadlineExceeded, "expected DeadlineExceeded, got %v", err)
}

func TestS3WarmupConcurrent(t *testing.T) {
	defer feature.TestSetFlag(t, feature.Flag, feature.S3Restore, true)()

	objs := make(map[string]*fakeS3Object)
	var handles []backend.Handle
	for i := range 8 {
		name := fmt.Sprintf("%02x%s", i, strings.Repeat("a", 62))
		h := backend.Handle{Type: backend.PackFile, Name: name}
		handles = append(handles, h)
		sc := "DEEP_ARCHIVE"
		if i%2 == 0 {
			sc = "GLACIER_IR"
		}
		objs[fmt.Sprintf("data/%02x/%s", i, name)] = &fakeS3Object{
			storageClass:  sc,
			restoreStatus: http.StatusAccepted,
		}
	}

	srv, _ := newFakeS3Server(objs)
	defer srv.Close()

	be := openTestS3Backend(t, srv, true, time.Minute)

	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			warming, err := be.Warmup(t.Context(), handles)
			if err != nil {
				errs <- err
				return
			}
			if len(warming) != 4 {
				errs <- fmt.Errorf("expected 4 warming handles, got %d", len(warming))
			}
		}()
	}
	wg.Wait()
	close(errs)

	for err := range errs {
		rtest.OK(t, err)
	}
}
