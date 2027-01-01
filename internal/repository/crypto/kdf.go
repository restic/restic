package crypto

import (
	"crypto/rand"
	"fmt"
	"time"

	"github.com/restic/restic/internal/errors"

	sscrypt "github.com/elithrar/simple-scrypt"
	"golang.org/x/crypto/scrypt"
)

const saltLength = 64

const (
	// maxKDFWork bounds N*p to prevent time-based DoS. With r=kdfR, this
	// also bounds the total CPU cost N*r*p. For the default N=32768, this
	// results in a limit of p=128. Modern CPUs as of 2027 calibrate to p < 16.
	maxKDFWork = 128 * 32768
	// kdfR is the only r accepted; all restic keys ever created use r=8.
	kdfR = 8

	// With r=8: V array = 1024*N bytes, B array = 1024*p bytes.
	maxKDFN  = 131072 // V array ≤ 128 MiB
	maxKDFPB = 16384  // B array ≤ 16 MiB

	// minKDFN gives a 16 MiB V array for new keys (~half Raspi 4 speed).
	minKDFN = 16384
	// maxKDFP caps p for new keys; validation allows up to maxKDFPB.
	maxKDFP = 128
)

// ErrInvalidParams is returned when scrypt parameters are outside the limits
// accepted by KDF. The parameters are taken from the key file, which a
// repository backend can replace, so they are checked before scrypt runs.
var ErrInvalidParams = errors.New("invalid scrypt parameters")

// TestAllowNonStandardR disables the r==kdfR check in validateParams.
// Only used by tests that load pre-built repositories created with r!=8.
var TestAllowNonStandardR bool

// Params are the default parameters used for the key derivation function KDF().
type Params struct {
	N int
	R int
	P int
}

// DefaultKDFParams are the default parameters used for Calibrate and KDF().
var DefaultKDFParams = Params{
	N: sscrypt.DefaultParams.N,
	R: sscrypt.DefaultParams.R,
	P: sscrypt.DefaultParams.P,
}

// Calibrate determines new KDF parameters for the current hardware.
func Calibrate(timeout time.Duration, memory int) (Params, error) {
	defaultParams := sscrypt.Params{
		N:       DefaultKDFParams.N,
		R:       DefaultKDFParams.R,
		P:       DefaultKDFParams.P,
		DKLen:   sscrypt.DefaultParams.DKLen,
		SaltLen: sscrypt.DefaultParams.SaltLen,
	}

	// simple-scrypt uses strict less-than for the memory budget; +1 MiB
	// allows an exact power-of-two budget to select that power of two.
	params, err := sscrypt.Calibrate(timeout, memory+1, defaultParams)
	if err != nil {
		return DefaultKDFParams, errors.Wrap(err, "scrypt.Calibrate")
	}

	return clampParams(Params{
		N: params.N,
		R: params.R,
		P: params.P,
	}), nil
}

// clampParams enforces bounds on calibration results for new keys.
// Below minKDFN, N and p are reset together: the buffer was calibrated
// for that smaller size, so the original p is meaningless.
func clampParams(p Params) Params {
	p.R = kdfR
	if p.N < minKDFN {
		p.N = minKDFN
		p.P = 1
		return p
	}
	if p.N > maxKDFN {
		panic("calibrate and maxKDFN are out of sync")
	}
	if p.P > maxKDFP {
		p.P = maxKDFP
	}
	if p.P < 1 {
		panic("invalid p value generated")
	}
	return p
}

// IsBelowMinimum is used to warn about weak existing key files.
func IsBelowMinimum(p Params) bool {
	return p.N < minKDFN
}

// validateParams enforces upper bounds that simple-scrypt's Params.Check
// does not cover, preventing DoS from hostile key files. Minimum strength
// is NOT checked — old repositories with weaker parameters must remain
// readable. Call only after Params.Check has succeeded.
func validateParams(p Params) error {
	// Params.Check requires N even; scrypt also requires a power of two.
	if p.N <= 1 || p.N&(p.N-1) != 0 {
		return fmt.Errorf("%w: N=%d is not a power of two", ErrInvalidParams, p.N)
	}
	// Rejecting r!=kdfR prevents r-amplified DoS: cost is proportional to
	// N*r*p, so large r with moderate N,p would bypass the work bound.
	if !TestAllowNonStandardR && p.R != kdfR {
		return fmt.Errorf("%w: r=%d, only r=%d is supported", ErrInvalidParams, p.R, kdfR)
	}
	if p.P < 1 {
		return fmt.Errorf("%w: p=%d must be positive", ErrInvalidParams, p.P)
	}

	if p.N > maxKDFN {
		return fmt.Errorf("%w: N=%d exceeds maximum %d", ErrInvalidParams, p.N, maxKDFN)
	}
	if p.P > maxKDFPB {
		return fmt.Errorf("%w: p=%d exceeds maximum %d", ErrInvalidParams, p.P, maxKDFPB)
	}

	if uint64(p.N)*uint64(p.P) > maxKDFWork {
		return fmt.Errorf("%w: N=%d p=%d exceeds work limit %d", ErrInvalidParams, p.N, p.P, maxKDFWork)
	}

	return nil
}

// KDF derives encryption and message authentication keys from the password
// using the supplied parameters N, R and P and the Salt.
func KDF(p Params, salt []byte, password string) (*Key, error) {
	if len(salt) != saltLength {
		return nil, errors.Errorf("scrypt() called with invalid salt bytes (len %d)", len(salt))
	}

	// make sure we have valid parameters
	params := sscrypt.Params{
		N:       p.N,
		R:       p.R,
		P:       p.P,
		DKLen:   sscrypt.DefaultParams.DKLen,
		SaltLen: len(salt),
	}

	if err := params.Check(); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidParams, err)
	}
	if err := validateParams(p); err != nil {
		return nil, err
	}

	derKeys := &Key{}

	keybytes := macKeySize + aesKeySize
	scryptKeys, err := scrypt.Key([]byte(password), salt, p.N, p.R, p.P, keybytes)
	if err != nil {
		return nil, errors.Wrap(err, "scrypt.Key")
	}

	if len(scryptKeys) != keybytes {
		return nil, errors.Errorf("invalid numbers of bytes expanded from scrypt(): %d", len(scryptKeys))
	}

	// first 32 byte of scrypt output is the encryption key
	copy(derKeys.EncryptionKey[:], scryptKeys[:aesKeySize])

	// next 32 byte of scrypt output is the mac key, in the form k||r
	macKeyFromSlice(&derKeys.MACKey, scryptKeys[aesKeySize:])

	return derKeys, nil
}

// NewSalt returns new random salt bytes to use with KDF(). If NewSalt returns
// an error, this is a grave situation and the program must abort and terminate.
func NewSalt() ([]byte, error) {
	buf := make([]byte, saltLength)
	n, err := rand.Read(buf)
	if n != saltLength || err != nil {
		panic("unable to read enough random bytes for new salt")
	}

	return buf, nil
}
