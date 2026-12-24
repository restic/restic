package main

import (
	"io/fs"
	"math"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/restic/restic/internal/errors"
	"github.com/restic/restic/internal/global"
	"github.com/restic/restic/internal/restic"
	rtest "github.com/restic/restic/internal/test"
)

func TestParsePercentage(t *testing.T) {
	testCases := []struct {
		input       string
		output      float64
		expectError bool
	}{
		{"0%", 0.0, false},
		{"1%", 1.0, false},
		{"100%", 100.0, false},
		{"123%", 123.0, false},
		{"123.456%", 123.456, false},
		{"0.742%", 0.742, false},
		{"-100%", -100.0, false},
		{" 1%", 0.0, true},
		{"1 %", 0.0, true},
		{"1% ", 0.0, true},
	}
	for _, testCase := range testCases {
		output, err := parsePercentage(testCase.input)

		if testCase.expectError {
			rtest.Assert(t, err != nil, "Expected error for case %s", testCase.input)
			rtest.Assert(t, output == 0.0, "Expected output to be 0.0, got %s", output)
		} else {
			rtest.Assert(t, err == nil, "Expected no error for case %s", testCase.input)
			rtest.Assert(t, math.Abs(testCase.output-output) < 0.00001, "Expected %f, got %f",
				testCase.output, output)
		}
	}
}

func TestStringToIntSlice(t *testing.T) {
	testCases := []struct {
		input       string
		output      []uint
		expectError bool
	}{
		{"3/5", []uint{3, 5}, false},
		{"1/100", []uint{1, 100}, false},
		{"abc", nil, true},
		{"1/a", nil, true},
		{"/", nil, true},
	}
	for _, testCase := range testCases {
		output, err := stringToIntSlice(testCase.input)

		if testCase.expectError {
			rtest.Assert(t, err != nil, "Expected error for case %s", testCase.input)
			rtest.Assert(t, output == nil, "Expected output to be nil, got %s", output)
		} else {
			rtest.Assert(t, err == nil, "Expected no error for case %s", testCase.input)
			rtest.Assert(t, len(output) == 2, "Invalid output length for case %s", testCase.input)
			rtest.Assert(t, reflect.DeepEqual(output, testCase.output), "Expected %f, got %f",
				testCase.output, output)
		}
	}
}

func checkIfFileWithSimilarNameExists(files []fs.DirEntry, fileName string) bool {
	found := false
	for _, file := range files {
		if file.IsDir() {
			dirName := file.Name()
			if strings.Contains(dirName, fileName) {
				found = true
			}
		}
	}
	return found
}

func TestPrepareCheckCache(t *testing.T) {
	// Create a temporary directory for the cache
	tmpDirBase := t.TempDir()

	testCases := []struct {
		opts           CheckOptions
		withValidCache bool
	}{
		{CheckOptions{WithCache: true}, true},   // Shouldn't create temp directory
		{CheckOptions{WithCache: false}, true},  // Should create temp directory
		{CheckOptions{WithCache: false}, false}, // Should create cache directory first, then temp directory
	}

	for _, testCase := range testCases {
		t.Run("", func(t *testing.T) {
			if !testCase.withValidCache {
				// remove tmpDirBase to simulate non-existing cache directory
				err := os.Remove(tmpDirBase)
				rtest.OK(t, err)
			}
			gopts := global.Options{CacheDir: tmpDirBase}
			cleanup := prepareCheckCache(testCase.opts, &gopts, restic.NewNoopPrinter())
			files, err := os.ReadDir(tmpDirBase)
			rtest.OK(t, err)

			if !testCase.opts.WithCache {
				// If using a temporary cache directory, the cache directory should exist
				// listing all directories inside tmpDirBase (cacheDir)
				// one directory should be tmpDir created by prepareCheckCache with 'restic-check-cache-' in path
				found := checkIfFileWithSimilarNameExists(files, "restic-check-cache-")
				if !found {
					t.Errorf("Expected temporary directory to exist, but it does not")
				}
			} else {
				// If not using the cache, the temp directory should not exist
				rtest.Assert(t, len(files) == 0, "expected cache directory not to exist, but it does: %v", files)
			}

			// Call the cleanup function to remove the temporary cache directory
			cleanup()

			// Verify that the cache directory has been removed
			files, err = os.ReadDir(tmpDirBase)
			rtest.OK(t, err)
			rtest.Assert(t, len(files) == 0, "Expected cache directory to be removed, but it still exists: %v", files)
		})
	}
}

func TestPrepareDefaultCheckCache(t *testing.T) {
	gopts := global.Options{CacheDir: ""}
	cleanup := prepareCheckCache(CheckOptions{}, &gopts, restic.NewNoopPrinter())
	_, err := os.ReadDir(gopts.CacheDir)
	rtest.OK(t, err)

	// Call the cleanup function to remove the temporary cache directory
	cleanup()

	// Verify that the cache directory has been removed
	_, err = os.ReadDir(gopts.CacheDir)
	rtest.Assert(t, errors.Is(err, os.ErrNotExist), "Expected cache directory to be removed, but it still exists")
}
