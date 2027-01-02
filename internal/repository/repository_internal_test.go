package repository

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"sort"
	"strings"
	"testing"

	"github.com/cenkalti/backoff/v4"
	"github.com/google/go-cmp/cmp"
	"github.com/klauspost/compress/zstd"
	"github.com/restic/restic/internal/backend"
	"github.com/restic/restic/internal/backend/mem"
	"github.com/restic/restic/internal/errors"
	"github.com/restic/restic/internal/repository/crypto"
	"github.com/restic/restic/internal/repository/index"
	"github.com/restic/restic/internal/repository/pack"
	"github.com/restic/restic/internal/restic"
	rtest "github.com/restic/restic/internal/test"
)

type mapcache map[backend.Handle]bool

func (c mapcache) Has(h backend.Handle) bool { return c[h] }

func TestSortCachedPacksFirst(t *testing.T) {
	var (
		blobs, sorted [100]*pack.PackedBlob

		cache = make(mapcache)
		r     = rand.New(rand.NewSource(1261))
	)

	for i := range len(blobs) {
		var id restic.ID
		r.Read(id[:])
		blobs[i] = &pack.PackedBlob{Pack: id, Blob: pack.Blob{}}

		if i%3 == 0 {
			h := backend.Handle{Name: id.String(), Type: backend.PackFile}
			cache[h] = true
		}
	}

	copy(sorted[:], blobs[:])
	sort.SliceStable(sorted[:], func(i, j int) bool {
		hi := backend.Handle{Type: backend.PackFile, Name: sorted[i].PackID().String()}
		hj := backend.Handle{Type: backend.PackFile, Name: sorted[j].PackID().String()}
		return cache.Has(hi) && !cache.Has(hj)
	})

	sortCachedPacksFirst(cache, blobs[:])
	rtest.Equals(t, sorted, blobs)
}

func BenchmarkSortCachedPacksFirst(b *testing.B) {
	const nblobs = 512 // Corresponds to a file of ca. 2GB.

	var (
		blobs [nblobs]*pack.PackedBlob
		cache = make(mapcache)
		r     = rand.New(rand.NewSource(1261))
	)

	for i := range nblobs {
		var id restic.ID
		r.Read(id[:])
		blobs[i] = &pack.PackedBlob{Pack: id, Blob: pack.Blob{}}

		if i%3 == 0 {
			h := backend.Handle{Name: id.String(), Type: backend.PackFile}
			cache[h] = true
		}
	}

	var cpy [nblobs]*pack.PackedBlob
	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		copy(cpy[:], blobs[:])
		sortCachedPacksFirst(cache, cpy[:])
	}
}

func BenchmarkLoadIndex(b *testing.B) {
	BenchmarkAllVersions(b, benchmarkLoadIndex)
}

func benchmarkLoadIndex(b *testing.B, version uint) {
	TestUseLowSecurityKDFParameters(b)

	repo, _, be := TestRepositoryWithVersion(b, version)
	idx := index.NewIndex()

	for range 5000 {
		idx.StorePack(restic.NewRandomID(), pack.Blobs{
			{
				BlobHandle: restic.NewRandomBlobHandle(),
				Length:     1234,
				Offset:     1235,
			},
		})
	}
	idx.Finalize()

	id, err := idx.SaveIndex(context.TODO(), &internalRepository{repo})
	rtest.OK(b, err)

	b.Logf("index saved as %v", id.Str())
	fi, err := be.Stat(context.TODO(), backend.Handle{Type: backend.IndexFile, Name: id.String()})
	rtest.OK(b, err)
	b.Logf("filesize is %v", fi.Size)

	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		_, err := loadIndex(context.TODO(), repo, id)
		rtest.OK(b, err)
	}
}

// loadIndex loads the index id from backend and returns it.
func loadIndex(ctx context.Context, repo restic.LoaderUnpacked, id restic.ID) (*index.Index, error) {
	buf, err := repo.LoadUnpacked(ctx, restic.IndexFile, id)
	if err != nil {
		return nil, err
	}

	return index.DecodeIndex(buf, id)
}

// buildPackfileWithoutHeader returns a manually built pack file without a header.
func buildPackfileWithoutHeader(blobSizes []int, key *crypto.Key, compress bool) (blobs pack.Blobs, packfile []byte) {
	opts := []zstd.EOption{
		// Set the compression level configured.
		zstd.WithEncoderLevel(zstd.SpeedDefault),
		// Disable CRC, we have enough checks in place, makes the
		// compressed data four bytes shorter.
		zstd.WithEncoderCRC(false),
		// Set a window of 512kbyte, so we have good lookbehind for usual
		// blob sizes.
		zstd.WithWindowSize(512 * 1024),
	}
	enc, err := zstd.NewWriter(nil, opts...)
	if err != nil {
		panic(err)
	}

	var offset uint
	for i, size := range blobSizes {
		plaintext := rtest.Random(800+i, size)
		id := restic.Hash(plaintext)
		uncompressedLength := uint(0)
		if compress {
			uncompressedLength = uint(len(plaintext))
			plaintext = enc.EncodeAll(plaintext, nil)
		}

		// we use a deterministic nonce here so the whole process is
		// deterministic, last byte is the blob index
		var nonce = []byte{
			0x15, 0x98, 0xc0, 0xf7, 0xb9, 0x65, 0x97, 0x74,
			0x12, 0xdc, 0xd3, 0x62, 0xa9, 0x6e, 0x20, byte(i),
		}

		before := len(packfile)
		packfile = append(packfile, nonce...)
		packfile = key.Seal(packfile, nonce, plaintext, nil)
		after := len(packfile)

		ciphertextLength := after - before

		blobs = append(blobs, pack.Blob{
			BlobHandle: restic.BlobHandle{
				Type: restic.DataBlob,
				ID:   id,
			},
			Length:             uint(ciphertextLength),
			UncompressedLength: uncompressedLength,
			Offset:             offset,
		})

		offset = uint(len(packfile))
	}

	return blobs, packfile
}

func TestStreamPack(t *testing.T) {
	TestAllVersions(t, testStreamPack)
}

func testStreamPack(t *testing.T, version uint) {
	dec, err := zstd.NewReader(nil)
	if err != nil {
		panic(dec)
	}
	defer dec.Close()

	// always use the same key for deterministic output
	key := testKey(t)

	blobSizes := []int{
		1522811,
		10,
		5231,
		18812,
		123123,
		12301,
		892242,
		28616,
		13351,
		252287,
		188883,
		18883,
	}

	var compress bool
	switch version {
	case 1:
		compress = false
	case 2:
		compress = true
	default:
		t.Fatal("test does not support repository version", version)
	}

	packfileBlobs, packfile := buildPackfileWithoutHeader(blobSizes, &key, compress)

	loadCalls := 0
	shortFirstLoad := false

	loadBytes := func(length int, offset int64) []byte {
		data := packfile

		if offset > int64(len(data)) {
			offset = 0
			length = 0
		}
		data = data[offset:]

		if length > len(data) {
			length = len(data)
		}
		if shortFirstLoad {
			length /= 2
			shortFirstLoad = false
		}

		return data[:length]
	}

	load := func(ctx context.Context, h backend.Handle, length int, offset int64, fn func(rd io.Reader) error) error {
		data := loadBytes(length, offset)
		if shortFirstLoad {
			data = data[:len(data)/2]
			shortFirstLoad = false
		}

		loadCalls++

		err := fn(bytes.NewReader(data))
		if err == nil {
			return nil
		}
		var permanent *backoff.PermanentError
		if errors.As(err, &permanent) {
			return err
		}

		// retry loading once
		return fn(bytes.NewReader(loadBytes(length, offset)))
	}

	// first, test regular usage
	t.Run("regular", func(t *testing.T) {
		tests := []struct {
			blobs          pack.Blobs
			calls          int
			shortFirstLoad bool
		}{
			{packfileBlobs[1:2], 1, false},
			{packfileBlobs[2:5], 1, false},
			{packfileBlobs[2:8], 1, false},
			{pack.Blobs{
				packfileBlobs[0],
				packfileBlobs[4],
				packfileBlobs[2],
			}, 1, false},
			{pack.Blobs{
				packfileBlobs[0],
				packfileBlobs[len(packfileBlobs)-1],
			}, 2, false},
			{packfileBlobs[:], 1, true},
		}

		for _, test := range tests {
			t.Run("", func(t *testing.T) {
				ctx := t.Context()

				gotBlobs := make(map[restic.ID]int)

				handleBlob := func(blob restic.BlobHandle, buf []byte, err error) error {
					gotBlobs[blob.ID]++

					id := restic.Hash(buf)
					if !id.Equal(blob.ID) {
						t.Fatalf("wrong id %v for blob %s returned", id, blob.ID)
					}

					return err
				}

				wantBlobs := make(map[restic.ID]int)
				for _, blob := range test.blobs {
					wantBlobs[blob.ID] = 1
				}

				loadCalls = 0
				shortFirstLoad = test.shortFirstLoad
				err := streamPack(ctx, load, nil, dec, &key, restic.ID{}, test.blobs, handleBlob)
				if err != nil {
					t.Fatal(err)
				}

				if !cmp.Equal(wantBlobs, gotBlobs) {
					t.Fatal(cmp.Diff(wantBlobs, gotBlobs))
				}
				rtest.Equals(t, test.calls, loadCalls)
			})
		}
	})
	shortFirstLoad = false

	// next, test invalid uses, which should return an error
	t.Run("invalid", func(t *testing.T) {
		tests := []struct {
			blobs pack.Blobs
			err   string
		}{
			{
				// pass one blob several times
				blobs: pack.Blobs{
					packfileBlobs[3],
					packfileBlobs[8],
					packfileBlobs[3],
					packfileBlobs[4],
				},
				err: "overlapping blobs in pack",
			},

			{
				// pass something that's not a valid blob in the current pack file
				blobs: pack.Blobs{
					{
						Offset: 123,
						Length: 20000,
					},
				},
				err: "ciphertext verification failed",
			},

			{
				// pass a blob that's too small
				blobs: pack.Blobs{
					{
						Offset: 123,
						Length: 10,
					},
				},
				err: "invalid blob length",
			},
		}

		for _, test := range tests {
			t.Run("", func(t *testing.T) {
				ctx := t.Context()

				handleBlob := func(blob restic.BlobHandle, buf []byte, err error) error {
					return err
				}

				err := streamPack(ctx, load, nil, dec, &key, restic.ID{}, test.blobs, handleBlob)
				if err == nil {
					t.Fatalf("wanted error %v, got nil", test.err)
				}

				if !strings.Contains(err.Error(), test.err) {
					t.Fatalf("wrong error returned, it should contain %q but was %q", test.err, err)
				}
			})
		}
	})
}

func TestBlobVerification(t *testing.T) {
	repo := TestRepository(t)

	type DamageType string
	const (
		damageData       DamageType = "data"
		damageCompressed DamageType = "compressed"
		damageCiphertext DamageType = "ciphertext"
	)

	for _, test := range []struct {
		damage DamageType
		msg    string
	}{
		{"", ""},
		{damageData, "hash mismatch"},
		{damageCompressed, "decompression failed"},
		{damageCiphertext, "ciphertext verification failed"},
	} {
		plaintext := rtest.Random(800, 1234)
		id := restic.Hash(plaintext)
		if test.damage == damageData {
			plaintext[42] ^= 0x42
		}

		uncompressedLength := uint(len(plaintext))
		plaintext = repo.getZstdEncoder().EncodeAll(plaintext, nil)

		if test.damage == damageCompressed {
			plaintext = plaintext[:len(plaintext)-8]
		}

		nonce := crypto.NewRandomNonce()
		ciphertext := append([]byte{}, nonce...)
		ciphertext = repo.Key().Seal(ciphertext, nonce, plaintext, nil)

		if test.damage == damageCiphertext {
			ciphertext[42] ^= 0x42
		}

		err := repo.verifyCiphertext(ciphertext, int(uncompressedLength), id)
		if test.msg == "" {
			rtest.Assert(t, err == nil, "expected no error, got %v", err)
		} else {
			rtest.Assert(t, strings.Contains(err.Error(), test.msg), "expected error to contain %q, got %q", test.msg, err)
		}
	}
}

func TestUnpackedVerification(t *testing.T) {
	repo := TestRepository(t)

	type DamageType string
	const (
		damageData       DamageType = "data"
		damageCompressed DamageType = "compressed"
		damageCiphertext DamageType = "ciphertext"
	)

	for _, test := range []struct {
		damage DamageType
		msg    string
	}{
		{"", ""},
		{damageData, "data mismatch"},
		{damageCompressed, "decompression failed"},
		{damageCiphertext, "ciphertext verification failed"},
	} {
		plaintext := rtest.Random(800, 1234)
		orig := append([]byte{}, plaintext...)
		if test.damage == damageData {
			plaintext[42] ^= 0x42
		}

		compressed := []byte{2}
		compressed = repo.getZstdEncoder().EncodeAll(plaintext, compressed)

		if test.damage == damageCompressed {
			compressed = compressed[:len(compressed)-8]
		}

		nonce := crypto.NewRandomNonce()
		ciphertext := append([]byte{}, nonce...)
		ciphertext = repo.Key().Seal(ciphertext, nonce, compressed, nil)

		if test.damage == damageCiphertext {
			ciphertext[42] ^= 0x42
		}

		err := repo.verifyUnpacked(ciphertext, restic.IndexFile, orig)
		if test.msg == "" {
			rtest.Assert(t, err == nil, "expected no error, got %v", err)
		} else {
			rtest.Assert(t, strings.Contains(err.Error(), test.msg), "expected error to contain %q, got %q", test.msg, err)
		}
	}
}

func testKey(t *testing.T) crypto.Key {
	const jsonKey = `{"mac":{"k":"eQenuI8adktfzZMuC8rwdA==","r":"k8cfAly2qQSky48CQK7SBA=="},"encrypt":"MKO9gZnRiQFl8mDUurSDa9NMjiu9MUifUrODTHS05wo="}`

	var key crypto.Key
	err := json.Unmarshal([]byte(jsonKey), &key)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func TestStreamPackFallback(t *testing.T) {
	dec, err := zstd.NewReader(nil)
	if err != nil {
		panic(dec)
	}
	defer dec.Close()

	test := func(t *testing.T, failLoad bool) {
		key := testKey(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		plaintext := rtest.Random(800, 42)
		blobID := restic.Hash(plaintext)
		blobs := pack.Blobs{
			{
				Length: uint(crypto.CiphertextLength(len(plaintext))),
				Offset: 0,
				BlobHandle: restic.BlobHandle{
					ID:   blobID,
					Type: restic.DataBlob,
				},
			},
		}

		var loadPack backendLoadFn
		if failLoad {
			loadPack = func(ctx context.Context, h backend.Handle, length int, offset int64, fn func(rd io.Reader) error) error {
				return errors.New("load error")
			}
		} else {
			loadPack = func(ctx context.Context, h backend.Handle, length int, offset int64, fn func(rd io.Reader) error) error {
				// just return an empty array to provoke an error
				data := make([]byte, length)
				return fn(bytes.NewReader(data))
			}
		}

		loadBlob := func(ctx context.Context, bh restic.BlobHandle, buf []byte) ([]byte, error) {
			if bh.ID == blobID {
				return plaintext, nil
			}
			return nil, errors.New("unknown blob")
		}

		blobOK := false
		handleBlob := func(blob restic.BlobHandle, buf []byte, err error) error {
			rtest.OK(t, err)
			rtest.Equals(t, blobID, blob.ID)
			rtest.Equals(t, plaintext, buf)
			blobOK = true
			return err
		}

		err := streamPack(ctx, loadPack, loadBlob, dec, &key, restic.ID{}, blobs, handleBlob)
		rtest.OK(t, err)
		rtest.Assert(t, blobOK, "blob failed to load")
	}

	t.Run("corrupted blob", func(t *testing.T) {
		test(t, false)
	})

	// test fallback for failed pack loading
	t.Run("failed load", func(t *testing.T) {
		test(t, true)
	})
}

// A key file is just JSON in the repository, so its "data" field can be any
// length an attacker with write access to the backend picks. Make sure a
// short one is rejected instead of tripping a slice bounds panic.
func TestOpenKeyShortData(t *testing.T) {
	for _, data := range [][]byte{nil, {}, make([]byte, 1), make([]byte, crypto.CiphertextLength(0)-1)} {
		be := mem.New()
		repo, err := New(be, Options{})
		rtest.OK(t, err)

		key := Key{
			KDF:  "scrypt",
			N:    1024,
			R:    8,
			P:    1,
			Salt: make([]byte, 64),
			Data: data,
		}
		buf, err := json.Marshal(key)
		rtest.OK(t, err)

		id := restic.Hash(buf)
		h := backend.Handle{Type: backend.KeyFile, Name: id.String()}
		rtest.OK(t, be.Save(context.TODO(), h, backend.NewByteReader(buf, be.Hasher())))

		_, err = openKey(context.TODO(), repo, id, "geheim")
		rtest.Assert(t, err != nil, "expected an error for key data of length %d", len(data))
		rtest.Assert(t, strings.Contains(err.Error(), "too short"),
			"expected a 'too short' error, got %v", err)
	}
}

// The config file is exempt from the ID check in LoadRaw, so a truncated one
// reaches the decryption path unfiltered.
func TestLoadUnpackedShortData(t *testing.T) {
	be := mem.New()
	repo, err := New(be, Options{})
	rtest.OK(t, err)

	h := backend.Handle{Type: backend.ConfigFile, Name: restic.ID{}.String()}
	rtest.OK(t, be.Save(context.TODO(), h, backend.NewByteReader([]byte{}, be.Hasher())))

	repo.key = crypto.NewRandomKey()
	_, err = repo.LoadUnpacked(context.TODO(), restic.ConfigFile, restic.ID{})
	rtest.Assert(t, err != nil && strings.Contains(err.Error(), "too short"),
		"expected a 'too short' error, got %v", err)
}

// TestPackBlobIteratorLengthMismatch checks that packBlobIterator.Next returns
// the plaintext together with an error on a length mismatch, keeping
// `repair packs` working.
func TestPackBlobIteratorLengthMismatch(t *testing.T) {
	repo := TestRepository(t)
	dec := repo.getZstdDecoder()

	plaintext := bytes.Repeat([]byte("wrong length "), 20)
	id := restic.Hash(plaintext)

	nonce := crypto.NewRandomNonce()
	ciphertext := append([]byte{}, nonce...)
	ciphertext = repo.key.Seal(ciphertext, nonce, repo.getZstdEncoder().EncodeAll(plaintext, nil), nil)

	tests := []struct {
		name      string
		delta     int
		wantError bool
	}{
		{"correct", 0, false},
		{"shorter", -10, true},
		{"longer", 10, true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			entry := pack.Blob{
				BlobHandle:         restic.BlobHandle{Type: restic.DataBlob, ID: id},
				Length:             uint(len(ciphertext)),
				Offset:             0,
				UncompressedLength: uint(len(plaintext) + test.delta),
			}

			// copy ciphertext as decryption happens in-place
			buf := append([]byte{}, ciphertext...)
			it := newPackBlobIterator(restic.ID{}, newByteReader(buf), 0, pack.Blobs{entry}, repo.key, dec)
			val, err := it.Next()
			rtest.OK(t, err)

			// the plaintext must always be returned so that repair packs can rewrite the pack
			rtest.Assert(t, bytes.Equal(val.Plaintext, plaintext), "plaintext bytes not returned")

			if test.wantError {
				rtest.Assert(t, val.Err != nil, "expected length mismatch error, got nil")
				rtest.Assert(t, strings.Contains(val.Err.Error(), "but the index claims"),
					"expected 'but the index claims' in error, got: %v", val.Err)
			} else {
				rtest.OK(t, val.Err)
			}
		})
	}
}

// TestLoadBlobWrongLength checks that LoadBlob fails when the plaintext length
// differs from the index entry.
func TestLoadBlobWrongLength(t *testing.T) {
	for _, delta := range []int{-10, 10} {
		t.Run(fmt.Sprintf("delta=%d", delta), func(t *testing.T) {
			repo := TestRepository(t)
			// use unique data per subtest to avoid contradictory index entries
			plaintext := bytes.Repeat([]byte(fmt.Sprintf("wrong length %d ", delta)), 20)
			id, _ := TestSaveBlobWithUncompressedLength(t, repo, plaintext, len(plaintext)+delta)

			_, err := repo.LoadBlob(context.TODO(), restic.BlobHandle{Type: restic.DataBlob, ID: id}, nil)
			rtest.Assert(t, err != nil, "expected length mismatch error, got nil")
			rtest.Assert(t, strings.Contains(err.Error(), "but the index claims"),
				"expected 'but the index claims' in error, got: %v", err)
		})
	}
}

// TestBlobsInPackContradictoryLengths checks that blobsInPack fails when index
// entries disagree on the plaintext length of the same blob.
func TestBlobsInPackContradictoryLengths(t *testing.T) {
	repo := TestRepository(t)

	plaintext := bytes.Repeat([]byte("test data "), 100)
	id := restic.Hash(plaintext)

	// save the blob normally first
	_, packID1 := TestSaveBlobWithUncompressedLength(t, repo, plaintext, len(plaintext))

	// save the same blob again with a different uncompressed length
	_, packID2 := TestSaveBlobWithUncompressedLength(t, repo, plaintext, len(plaintext)-10)

	_, err := repo.blobsInPack(packID1, []restic.BlobHandle{{Type: restic.DataBlob, ID: id}})
	rtest.Assert(t, err != nil, "expected error for contradictory lengths, got nil")
	rtest.Assert(t, strings.Contains(err.Error(), "different lengths"),
		"expected 'different lengths' in error, got: %v", err)

	// same for the other pack
	_, err = repo.blobsInPack(packID2, []restic.BlobHandle{{Type: restic.DataBlob, ID: id}})
	rtest.Assert(t, err != nil, "expected error for contradictory lengths, got nil")
	rtest.Assert(t, strings.Contains(err.Error(), "different lengths"),
		"expected 'different lengths' in error, got: %v", err)
}

// TestLoadBlobContradictoryLengths checks that LoadBlob fails when index
// entries disagree on the plaintext length of the same blob.
func TestLoadBlobContradictoryLengths(t *testing.T) {
	repo := TestRepository(t)

	plaintext := bytes.Repeat([]byte("test data "), 100)
	id := restic.Hash(plaintext)

	// save the blob normally first
	TestSaveBlobWithUncompressedLength(t, repo, plaintext, len(plaintext))

	// save the same blob again with a different uncompressed length
	TestSaveBlobWithUncompressedLength(t, repo, plaintext, len(plaintext)-10)

	_, err := repo.LoadBlob(context.TODO(), restic.BlobHandle{Type: restic.DataBlob, ID: id}, nil)
	rtest.Assert(t, err != nil, "expected error for contradictory lengths, got nil")
	rtest.Assert(t, strings.Contains(err.Error(), "different lengths"),
		"expected 'different lengths' in error, got: %v", err)
}
