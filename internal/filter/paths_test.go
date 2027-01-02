package filter

import (
	"fmt"
	"testing"
)

// A pathSet answers like list for every path, with paths among other
// patterns, the case of a restore of chosen files and folders.
func TestPathSetAnswersLikeList(t *testing.T) {
	patterns := []string{
		"/home/user/doc",
		"/home/user/photos/2026/a.jpg",
		"/home/user/photos/2026/b.jpg",
		"/home/user/photos 2026/c d.jpg",
		"/home/user/$$x",
		"/srv",
		"/home/other/*.go",
		"README.md",
		"/home/**/cache",
	}
	paths := []string{
		"/", "/home", "/home/user", "/home/user/doc", "/home/user/doc/x.txt",
		"/home/user/doc/sub/y", "/home/user/docs", "/home/user/do",
		"/home/user/photos", "/home/user/photos/2026", "/home/user/photos/2026/a.jpg",
		"/home/user/photos/2026/c.jpg", "/home/user/photos/2025/a.jpg",
		"/home/user/photos 2026", "/home/user/photos 2026/c d.jpg",
		"/srv", "/srv/a/b/c", "/srvx", "/home/other/a.go", "/home/other/a.c",
		"/home/x/README.md", "/home/a/b/cache", "/home/a/b/cache/f", "/other",
		"/home/user/$x", "/home/user/$$x",
	}
	for _, withRest := range []bool{true, false} {
		list := patterns
		if !withRest {
			list = patterns[:6]
		}
		parsed := ParsePatterns(list)
		set, rest := splitPaths(parsed)
		if set == nil {
			t.Fatal("no paths found among the patterns")
		}
		if want := len(parsed) - 6; len(rest) != want {
			t.Fatalf("rest: want %d patterns, got %d", want, len(rest))
		}
		include := IncludeByPattern(list, func(msg string, args ...any) { t.Fatalf(msg, args...) })
		for _, path := range paths {
			wantMatched, wantChild, err := ListWithChild(parsed, path)
			if err != nil {
				t.Fatal(err)
			}
			matched, child := include(path)
			if matched != wantMatched || child != wantChild {
				t.Errorf("%v (all patterns: %v): want %v %v, got %v %v", path, withRest, wantMatched, wantChild, matched, child)
			}
		}
	}
}

// A negated pattern keeps the patterns in order: nothing is taken out.
func TestPathSetNotWithNegatedPatterns(t *testing.T) {
	parsed := ParsePatterns([]string{"/a/b", "!/a/b/c"})
	if set, rest := splitPaths(parsed); set != nil || len(rest) != 2 {
		t.Fatalf("want no set and both patterns, got %v and %d", set, len(rest))
	}
	include := IncludeByPattern([]string{"/a/b", "!/a/b/c"}, nil)
	if matched, _ := include("/a/b/c"); matched {
		t.Fatal("/a/b/c is excluded by the negated pattern")
	}
	if matched, _ := include("/a/b/d"); !matched {
		t.Fatal("/a/b/d is included")
	}
}

// Wildcards, "**", classes of more than one character and relative
// patterns are not paths.
func TestPathSetOnlyTakesPaths(t *testing.T) {
	for _, pattern := range []string{"/a/*", "/a/[ab]", "/a/[^a]", "/a/[a-c]", "/a/[*", "/a/b?", "/a/b\\*", "/a/**/b", "a/b", "b"} {
		if set, _ := splitPaths(ParsePatterns([]string{pattern})); set != nil {
			t.Errorf("%v is not a path", pattern)
		}
	}
}

// A hundred thousand paths chosen out of a revision: each look is a few
// map lookups, not a hundred thousand matches.
func TestPathSetManyPaths(t *testing.T) {
	var patterns []string
	for i := 0; i < 100000; i++ {
		patterns = append(patterns, fmt.Sprintf("/data/folder%d/file%d.txt", i%500, i))
	}
	include := IncludeByPattern(patterns, nil)
	for i := 0; i < 200000; i++ {
		path := fmt.Sprintf("/data/folder%d/file%d.txt", i%500, i)
		matched, child := include(path)
		if want := i < 100000; matched != want || child != want {
			t.Fatalf("%v: want %v, got %v %v", path, want, matched, child)
		}
	}
	if matched, child := include("/data/folder7"); matched || !child {
		t.Fatalf("/data/folder7: want false true, got %v %v", matched, child)
	}
}

// A name containing *, ? or [ is written with classes of one character, as
// Backspace writes it: such a pattern is a path, and is answered as
// restic's own matching answers it.
func TestPathSetTakesNamesWrittenWithClasses(t *testing.T) {
	patterns := []string{"/a/[[]1].txt", "/a/x[*]y", "/a/q[?]", "/a/sp[ ]", "/a/é[é]", "/b/[[]draft]/c"}
	parsed := ParsePatterns(patterns)
	set, rest := splitPaths(parsed)
	if set == nil || len(rest) != 0 {
		t.Fatalf("want every pattern taken as a path, got %v and %d left", set, len(rest))
	}
	include := IncludeByPattern(patterns, func(msg string, args ...any) { t.Fatalf(msg, args...) })
	for _, path := range []string{
		"/a", "/a/[1].txt", "/a/1].txt", "/a/x*y", "/a/xzy", "/a/q?", "/a/qz", "/a/sp ", "/a/sp",
		"/a/éé", "/a/éx", "/b", "/b/[draft]", "/b/[draft]/c", "/b/[draft]/c/d", "/b/d", "/b/[draft]/x",
	} {
		wantMatched, wantChild, err := ListWithChild(parsed, path)
		if err != nil {
			t.Fatal(err)
		}
		matched, child := include(path)
		if matched != wantMatched || child != wantChild {
			t.Errorf("%v: want %v %v, got %v %v", path, wantMatched, wantChild, matched, child)
		}
	}
	if matched, _ := include("/a/x*y"); !matched {
		t.Error("/a/x*y is named")
	}
	if matched, _ := include("/a/xzy"); matched {
		t.Error("/a/xzy is not named")
	}
}
