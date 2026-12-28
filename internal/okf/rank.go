package okf

import (
	"math"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Ranked search without an index or a model: every word of the query counts,
// in any order, rare words more than common ones, and a hit in the title more
// than one in the text. Reading the files is what takes the time, not this.

var stopWords = map[string]bool{
	"a": true, "an": true, "and": true, "are": true, "as": true, "at": true, "be": true, "by": true, "can": true, "do": true, "does": true,
	"for": true, "from": true, "has": true, "have": true, "how": true, "in": true, "is": true, "it": true, "its": true, "of": true, "on": true,
	"or": true, "our": true, "should": true, "that": true, "the": true, "this": true, "to": true, "was": true, "we": true, "what": true,
	"when": true, "where": true, "which": true, "why": true, "with": true, "you": true,
}

// words splits a text into lower-case words. A name like RefundOrder also
// yields its parts, so it is found by either.
func words(s string) []string {
	var out []string
	for _, w := range strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r) }) {
		start, parts, prev := 0, 0, rune(0)
		for i, r := range w {
			if i > 0 && unicode.IsUpper(r) && unicode.IsLower(prev) {
				out = append(out, strings.ToLower(w[start:i]))
				start = i
				parts++
			}
			prev = r
		}
		if parts > 0 {
			out = append(out, strings.ToLower(w[start:]))
		}
		out = append(out, strings.ToLower(w))
	}
	return out
}

// stem makes the common English forms of a word equal: refund, refunds,
// refunded, refunding. It need not be right, only the same on both sides.
func stem(w string) string {
	if len(w) < 4 || strings.IndexFunc(w, unicode.IsDigit) >= 0 {
		return w
	}
	for _, end := range []string{"ing", "ed", "es", "s"} {
		if t := strings.TrimSuffix(w, end); t != w && len(t) >= 3 && !(end == "s" && strings.HasSuffix(t, "s")) {
			w = t
			break
		}
	}
	if len(w) > 3 {
		w = strings.TrimSuffix(w, "e")
	}
	if strings.HasSuffix(w, "y") {
		w = w[:len(w)-1] + "i"
	}
	return w
}

type term struct{ word, stem string }

func terms(query string) []term {
	var all, some []term
	seen := map[string]bool{}
	for _, w := range words(query) {
		t := term{w, stem(w)}
		if seen[t.stem] {
			continue
		}
		seen[t.stem] = true
		all = append(all, t)
		if !stopWords[w] {
			some = append(some, t)
		}
	}
	if len(some) > 0 {
		return some
	}
	return all
}

// hits counts a term in a text. The start of a word counts for half, which
// also makes a search work while it is still being typed.
func (t term) hits(list []string) float64 {
	n := 0.0
	for _, w := range list {
		if w == t.word || stem(w) == t.stem {
			n++
		} else if utf8.RuneCountInString(t.word) >= 3 && strings.HasPrefix(w, t.word) {
			n += 0.5
		}
	}
	return n
}

// side is what a document says about itself besides its title and text.
func side(d *Doc) string {
	s := d.Description() + " " + d.str("project") + " " + strings.TrimSuffix(path.Base(d.Path), ".md")
	for _, t := range d.Tags() {
		// every memory carries these, so they say nothing about this one
		if t != "memory" && !strings.HasPrefix(t, "agent:") {
			s += " " + t
		}
	}
	return s
}

// rank scores documents against a query; zero means no match. A document that
// contains the query as it is written always matches.
func rank(docs []*Doc, query string) []float64 {
	ts := terms(query)
	phrase := strings.ToLower(strings.TrimSpace(query))
	scores, found := make([]float64, len(docs)), make([]int, len(docs))
	per := make([][]float64, len(ts))
	for i := range per {
		per[i] = make([]float64, len(docs))
	}
	for d, doc := range docs {
		title, near, body := words(doc.Title()), words(side(doc)), words(doc.Body)
		for i, t := range ts {
			// a word said ten times is not ten times as relevant
			sat := func(n float64) float64 { return n / (n + 1.2) }
			s := 5*sat(t.hits(title)) + 2*sat(t.hits(near)) + 2*sat(t.hits(body))
			if per[i][d] = s; s > 0 {
				found[d]++
			}
		}
		if strings.Contains(strings.ToLower(doc.Title()), phrase) {
			scores[d] = 4
		} else if strings.Contains(strings.ToLower(doc.Path+"\n"+doc.Description()+"\n"+strings.Join(doc.Tags(), "\n")+"\n"+doc.Body), phrase) {
			scores[d] = 2
		}
	}
	for i := range ts {
		in := 0
		for _, s := range per[i] {
			if s > 0 {
				in++
			}
		}
		rare := math.Log(1 + (float64(len(docs)-in)+0.5)/(float64(in)+0.5))
		for d, s := range per[i] {
			// one that has all the words comes before one that has a few
			scores[d] += s * rare * float64(found[d]) / float64(len(ts))
		}
	}
	return scores
}
