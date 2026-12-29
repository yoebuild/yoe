package query

import (
	"sort"
	"strings"
)

// Context carries the live data needed for value-side completion.
type Context struct {
	Modules []string
	Units   []string
	Distros []string
}

// fieldCompletions and shortcutCompletions are the candidates suggested
// when the token has no `:`. They overlap intentionally: typing "im"
// completes "images" (shortcut), typing "mo" completes "module:".
var fieldCompletions = []string{"distro:", "in:", "module:", "status:", "type:"}
var shortcutCompletions = []string{"building", "containers", "failed", "images"}

var typeValues = []string{"container", "image", "unit"}

// statusValues mirrors the lowercase strings statusKey() emits in the
// TUI. "stale" is reserved for a planned status that isn't emitted yet
// — leaving it out of completion avoids offering a value that silently
// matches nothing.
var statusValues = []string{"building", "cached", "failed", "pending"}

// Complete returns candidate completions for the token under `cursor`.
// start/end describe the byte range of the token to be replaced.
// Candidates are sorted deterministically. Empty result when there is
// nothing to suggest.
func Complete(input string, ctx Context) (start, end int, candidates []string) {
	start, end = lastTokenSpan(input)
	tok := strings.ToLower(input[start:end])

	if i := strings.IndexByte(tok, ':'); i >= 0 {
		field := tok[:i]
		val := tok[i+1:]
		switch field {
		case "type":
			return start, end, prefixMatch(typeValues, val)
		case "status":
			return start, end, prefixMatch(statusValues, val)
		case "module":
			return start, end, prefixMatch(ctx.Modules, val)
		case "in":
			return start, end, prefixMatch(ctx.Units, val)
		case "distro":
			return start, end, prefixMatch(ctx.Distros, val)
		}
		return start, end, nil
	}

	// No colon — could be a field name, a view shortcut, or a bare
	// term. Try field+shortcut prefix-matches first; if either yields,
	// return them. Otherwise fall back to substring match against unit
	// names (the bare-term semantics).
	var out []string
	for _, c := range fieldCompletions {
		if strings.HasPrefix(c, tok) {
			out = append(out, c)
		}
	}
	for _, c := range shortcutCompletions {
		if strings.HasPrefix(c, tok) {
			out = append(out, c)
		}
	}
	if len(out) > 0 {
		sort.Strings(out)
		return start, end, out
	}
	return start, end, substringMatch(ctx.Units, tok)
}

// lastTokenSpan returns the byte range of the token being typed — the
// run of non-space characters at the end of input.
//
// Completion only ever applies to the end of the query. The field used
// to take a cursor position and complete the token around it, which
// looked more general but had one caller that always passed the end of
// the string: the query field is append-only, with no way to move the
// caret into the middle of it.
func lastTokenSpan(input string) (int, int) {
	start := len(input)
	for start > 0 && input[start-1] != ' ' {
		start--
	}
	return start, len(input)
}

func prefixMatch(pool []string, prefix string) []string {
	if prefix == "" {
		out := append([]string(nil), pool...)
		sort.Strings(out)
		return out
	}
	var out []string
	for _, s := range pool {
		if strings.HasPrefix(strings.ToLower(s), prefix) {
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

func substringMatch(pool []string, needle string) []string {
	if needle == "" {
		return nil
	}
	var out []string
	for _, s := range pool {
		if strings.Contains(strings.ToLower(s), needle) {
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}
