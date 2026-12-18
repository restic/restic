package filter

import (
	"strings"
	"unicode/utf8"
)

// pathSet holds the absolute patterns without wildcards, such as a list of
// the files and folders chosen for a restore. Matching such a pattern is
// comparing the first components of a path with it, so instead of running
// match for each one, pathSet looks up the path and each folder above it:
// the cost depends on the depth of the path, not on the number of patterns.
type pathSet struct {
	// paths holds each pattern, parents every folder above one.
	paths   map[string]struct{}
	parents map[string]struct{}
}

// isPath reports whether the pattern names one path: absolute, not negated,
// without "**" and without wildcards. A class of one character, such as
// "[*]" or "[[]", matches only that character: it is how a name containing
// a wildcard character is written, so such a name is a path too.
func (pattern Pattern) isPath() bool {
	if pattern.isNegated || len(pattern.parts) == 0 || pattern.parts[0].pattern != "/" {
		return false
	}
	for _, part := range pattern.parts {
		if _, ok := part.literal(); !ok {
			return false
		}
	}
	return true
}

// literal returns the name a part matches when it matches only one: a
// simple part, or one whose wildcards are all classes of one character.
// Anything else, a backslash included (an escape except on Windows), is
// left to filepath.Match.
func (part patternPart) literal() (string, bool) {
	if part.pattern == "" {
		return "", false
	}
	if part.isSimple {
		return part.pattern, true
	}
	var name strings.Builder
	for i := 0; i < len(part.pattern); i++ {
		switch c := part.pattern[i]; c {
		case '*', '?', '\\':
			return "", false
		case '[':
			r, size := utf8.DecodeRuneInString(part.pattern[i+1:])
			end := i + 1 + size
			if size == 0 || r == utf8.RuneError || r == '^' || r == '-' || r == ']' || r == '\\' ||
				end >= len(part.pattern) || part.pattern[end] != ']' {
				return "", false
			}
			name.WriteRune(r)
			i = end
		default:
			name.WriteByte(c)
		}
	}
	return name.String(), true
}

// splitPaths returns a pathSet of the patterns that name one path and the
// other patterns. With a negated pattern the order of the patterns matters,
// so nothing is taken out.
func splitPaths(patterns []Pattern) (*pathSet, []Pattern) {
	for _, pattern := range patterns {
		if pattern.isNegated {
			return nil, patterns
		}
	}
	set := &pathSet{paths: map[string]struct{}{}, parents: map[string]struct{}{}}
	var rest []Pattern
	for _, pattern := range patterns {
		if !pattern.isPath() {
			rest = append(rest, pattern)
			continue
		}
		var key strings.Builder
		for i, part := range pattern.parts {
			if i > 0 {
				set.parents[key.String()] = struct{}{}
				key.WriteByte(0)
			}
			name, _ := part.literal()
			key.WriteString(name)
		}
		set.paths[key.String()] = struct{}{}
	}
	if len(set.paths) == 0 {
		return nil, patterns
	}
	return set, rest
}

// list returns what list(patterns, true, str) returns for the patterns in
// the set: whether a pattern names the path or a folder above it, and
// whether one may match something inside it.
func (set *pathSet) list(strs []string) (matched bool, childMayMatch bool) {
	var key strings.Builder
	for i, part := range strs {
		if i > 0 {
			key.WriteByte(0)
		}
		key.WriteString(part)
		if _, ok := set.paths[key.String()]; ok {
			return true, true
		}
	}
	_, ok := set.parents[key.String()]
	return false, ok
}
