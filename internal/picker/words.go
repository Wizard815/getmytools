package picker

import (
	"strings"
	"unicode"
)

var stop = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`a an the and or but if then so to of in on at by for from with without into onto
	is are was were be been being it its this that these those there here i me my we our you your he she they them
	do does did doing done can could would should will shall may might must want need needs like please just also
	some any all each every what which who whom whose when where why how up out about over under again more most
	get got give tool tools use using used make thing things something help let lets im ill id`) {
		stop[w] = true
	}
}

// Words splits text into lower-case search words: snake_case, kebab-case
// and camelCase are split, common words are dropped, and plain endings
// (s, es, ing, ed) are cut so "logs", "logging" and "log" meet.
func Words(text string) []string {
	var out []string
	var cur []rune
	flush := func() {
		if len(cur) == 0 {
			return
		}
		w := stem(strings.ToLower(string(cur)))
		cur = cur[:0]
		if len(w) < 2 || stop[w] {
			return
		}
		out = append(out, w)
	}
	rs := []rune(text)
	for i, r := range rs {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			if unicode.IsUpper(r) && i > 0 && unicode.IsLower(rs[i-1]) {
				flush()
			}
			cur = append(cur, r)
		default:
			flush()
		}
	}
	flush()
	return out
}

func stem(w string) string {
	if stop[w] {
		return w
	}
	for _, suf := range []string{"ing", "ies", "es", "ed", "s"} {
		if len(w) > len(suf)+2 && strings.HasSuffix(w, suf) {
			base := strings.TrimSuffix(w, suf)
			if suf == "ies" {
				return base + "y"
			}
			if suf == "es" && !strings.HasSuffix(base, "s") && !strings.HasSuffix(base, "x") && !strings.HasSuffix(base, "ch") && !strings.HasSuffix(base, "sh") {
				return base + "e"
			}
			if strings.HasSuffix(w, "ss") {
				return w
			}
			if (suf == "ing" || suf == "ed") && len(base) > 2 && base[len(base)-1] == base[len(base)-2] {
				base = base[:len(base)-1]
			}
			return base
		}
	}
	return w
}

// Unique drops repeats, keeping order.
func Unique(ws []string) []string {
	seen := map[string]bool{}
	out := ws[:0:0]
	for _, w := range ws {
		if !seen[w] {
			seen[w] = true
			out = append(out, w)
		}
	}
	return out
}
