package b2_test

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/Backblaze/blazer/x/b2sim"
	"github.com/restic/restic/internal/backend"
	"github.com/restic/restic/internal/backend/b2"
	"github.com/restic/restic/internal/backend/limiter"
	"github.com/restic/restic/internal/backend/location"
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

// simulatorFactory routes Create and Open through the same
// in-memory B2 simulator.
type simulatorFactory struct {
	location.Factory
	rt http.RoundTripper
}

func (f simulatorFactory) Create(ctx context.Context, cfg any, _ http.RoundTripper, lim limiter.Limiter, errorLog func(string, ...any)) (backend.Backend, error) {
	return f.Factory.Create(ctx, cfg, f.rt, lim, errorLog)
}

func (f simulatorFactory) Open(ctx context.Context, cfg any, _ http.RoundTripper, lim limiter.Limiter, errorLog func(string, ...any)) (backend.Backend, error) {
	return f.Factory.Open(ctx, cfg, f.rt, lim, errorLog)
}

func TestBackendB2Simulator(t *testing.T) {
	sim := b2sim.New()

	suite := &test.Suite[b2.Config]{
		WaitForDelayedRemoval: 10 * time.Second,
		NewConfig: func() (*b2.Config, error) {
			cfg := b2.NewConfig()
			cfg.AccountID = "b2sim-account"
			cfg.Key = options.NewSecretString("b2sim-key")
			cfg.Bucket = "b2sim-bucket"
			cfg.Prefix = "test"
			return &cfg, nil
		},
		Factory: simulatorFactory{Factory: b2.NewFactory(), rt: sim},
	}

	suite.RunTests(t)
}
