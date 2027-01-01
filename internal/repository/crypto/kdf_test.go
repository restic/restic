package crypto

import (
	"errors"
	"testing"
	"time"

	rtest "github.com/restic/restic/internal/test"
)

func TestCalibrate(t *testing.T) {
	params, err := Calibrate(25*time.Millisecond, 50)
	rtest.OK(t, err)
	rtest.Assert(t, params.N >= minKDFN && params.N <= maxKDFN,
		"calibrated N=%d outside [%d, %d] for %+v", params.N, minKDFN, maxKDFN, params)
	rtest.Assert(t, params.P >= 1 && params.P <= maxKDFP && params.R == kdfR && params.N&(params.N-1) == 0,
		"unexpected parameters %+v", params)
	t.Logf("testing calibrate, params after: %v", params)
}

func TestClampParams(t *testing.T) {
	tests := []struct {
		name string
		in   Params
		want Params
	}{
		{"below min N resets to floor", Params{N: 16, R: 8, P: 40}, Params{N: minKDFN, R: kdfR, P: 1}},
		{"within bounds kept", Params{N: 1 << 15, R: 8, P: 8}, Params{N: 1 << 15, R: kdfR, P: 8}},
		{"above max P clamped", Params{N: 1 << 15, R: 8, P: maxKDFP + 50}, Params{N: 1 << 15, R: kdfR, P: maxKDFP}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rtest.Equals(t, tt.want, clampParams(tt.in))
		})
	}
}

func TestIsBelowMinimum(t *testing.T) {
	tests := []struct {
		name   string
		params Params
		want   bool
	}{
		{"at minimum", Params{N: minKDFN, R: kdfR, P: 1}, false},
		{"below minimum memory", Params{N: minKDFN / 2, R: kdfR, P: 1}, true},
		{"well above minimum", Params{N: 2 * minKDFN, R: kdfR, P: 8}, false},
		{"invalid zero params", Params{N: 0, R: 0, P: 0}, true},
		{"weak but valid", Params{N: 128, R: kdfR, P: 1}, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rtest.Equals(t, tt.want, IsBelowMinimum(tt.params))
		})
	}
}

func TestValidateParams(t *testing.T) {
	tests := []struct {
		name    string
		params  Params
		wantErr bool
	}{
		{"valid minimum", Params{N: 16384, R: 8, P: 1}, false},
		{"valid OWASP default", Params{N: 131072, R: 8, P: 1}, false},
		{"valid typical host", Params{N: 32768, R: 8, P: 8}, false},
		{"valid weak but safe", Params{N: 128, R: 8, P: 1}, false},

		{"N not power of two", Params{N: 1000, R: 8, P: 1}, true},
		{"N too small", Params{N: 1, R: 8, P: 1}, true},
		{"N zero", Params{N: 0, R: 8, P: 1}, true},
		{"P zero", Params{N: 16384, R: 8, P: 0}, true},
		{"R zero", Params{N: 16384, R: 0, P: 1}, true},
		{"R not 8", Params{N: 16384, R: 1, P: 1}, true},
		{"R too large", Params{N: 16384, R: 16, P: 1}, true},

		{"V array too large", Params{N: 1 << 18, R: 8, P: 1}, true},
		{"B array too large", Params{N: 2, R: 8, P: 1 << 20}, true},
		{"CPU work too large", Params{N: 131072, R: 8, P: 100}, true},
		{"CPU work at limit", Params{N: 65536, R: 8, P: 64}, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateParams(tt.params)
			if tt.wantErr {
				rtest.Assert(t, errors.Is(err, ErrInvalidParams),
					"validateParams(%+v) = %v, want ErrInvalidParams", tt.params, err)
			} else {
				rtest.OK(t, err)
			}
		})
	}
}

func TestKDFRejectsExcessiveParameters(t *testing.T) {
	// Verify that ErrInvalidParams propagates through the full KDF call chain.
	// Detailed validation cases are covered by TestValidateParams.
	salt := make([]byte, saltLength)

	_, err := KDF(Params{N: 1 << 18, R: 8, P: 1}, salt, "secret")
	rtest.Assert(t, errors.Is(err, ErrInvalidParams), "large N: %v", err)

	_, err = KDF(Params{N: 2, R: 8, P: 1 << 20}, salt, "secret")
	rtest.Assert(t, errors.Is(err, ErrInvalidParams), "large B array: %v", err)

	_, err = KDF(Params{N: 16384, R: 16, P: 1}, salt, "secret")
	rtest.Assert(t, errors.Is(err, ErrInvalidParams), "r not 8: %v", err)
}

func TestKDFAcceptsSmallParameters(t *testing.T) {
	// Small parameters are accepted for existing key files — validateParams
	// only enforces upper bounds, not minimum strength.
	salt := make([]byte, saltLength)
	key, err := KDF(Params{N: 128, R: 8, P: 1}, salt, "secret")
	rtest.OK(t, err)
	rtest.Assert(t, key.Valid(), "expected a valid key")
}
