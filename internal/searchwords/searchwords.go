// Package searchwords provides the small, shared vocabulary for context search.
package searchwords

import (
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

type Form struct {
	Text   string
	Prefix bool
}

type Word struct {
	Text  string
	Forms []Form
	Digit bool
}

var stop = func() map[string]bool {
	m := map[string]bool{}
	for _, s := range strings.Fields(`почему зачем отчего как какой какая какие какого какую каким какими какому каком каких что чем кто где когда так именно это этот эта эти этого этим а и или но не ни на в во с со к по у о об от до для из за при же бы ли то мы вы они он она был была было были есть нет вместо лучше надо нужно сделано сделали выбрали выбран выбрана выбрано выбрать выбираем выбирает выбирают выбирали выбор решили решать решаем решает решают решение решения решений решено используем использовать используется использовали используют причина причины причиной причину
why what how who when where which the a an is are was were be do does did we you it this that to of in on at for from by with and or not no but so instead rather than use used uses using choose chooses choosing chose chosen choice choices decide decides deciding decided decision decisions reason reasons made make makes making`) {
		m[s] = true
	}
	return m
}()

var endings = func() []string {
	e := strings.Fields(`аются яются ается яется ются ется ится ятся аться иться ения ение ению ений иями ями ами иях ией ого его ому ему ыми ими ают яют ает яет ать ять ить еть али или ели ый ий ой ая яя ое ее ые ие ов ев ей ах ях ам ям ом ем ую юю ию ия ии ью а я о е ы и у ю ь й`)
	sort.SliceStable(e, func(i, j int) bool { return utf8.RuneCountInString(e[i]) > utf8.RuneCountInString(e[j]) })
	return e
}()

func normalized(s string) string { return strings.ReplaceAll(strings.ToLower(s), "ё", "е") }

func trim(s string) string {
	return strings.TrimFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

func parts(s string) []string {
	s = trim(strings.ToLower(s))
	if s == "" {
		return nil
	}
	hasDigit := false
	for _, r := range s {
		if unicode.IsDigit(r) {
			hasDigit = true
			break
		}
	}
	if hasDigit {
		s = strings.Map(func(r rune) rune {
			if unicode.IsControl(r) || r == '"' || r == '\'' || r == '\\' {
				return -1
			}
			return r
		}, s)
		if s == "" {
			return nil
		}
		return []string{s}
	}
	return strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) })
}

func makeWord(s string) Word {
	w := Word{Text: s, Forms: []Form{{s, false}}}
	for _, r := range s {
		if unicode.IsDigit(r) {
			w.Digit = true
			if len(s) >= 7 && len(s) <= 40 && strings.IndexFunc(s, func(r rune) bool { return !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') }) < 0 {
				w.Forms = append(w.Forms, Form{s, true})
			}
			return w
		}
	}
	cyr := false
	for _, r := range s {
		if unicode.In(r, unicode.Cyrillic) {
			cyr = true
			break
		}
	}
	if cyr {
		if len([]rune(s)) >= 3 {
			w.Forms = append(w.Forms, Form{s, true})
		}
		for _, e := range endings {
			if !strings.HasSuffix(s, e) {
				continue
			}
			stem := strings.TrimSuffix(s, e)
			min := 3
			if n := len([]rune(e)); n == 2 {
				min = 4
			} else if n > 2 {
				min = 5
			}
			if len([]rune(stem)) >= min {
				w.Forms = append(w.Forms, Form{stem, true})
				break
			}
		}
	} else {
		if len(s) >= 4 {
			w.Forms = append(w.Forms, Form{s, true})
		}
		for _, e := range []string{"ing", "ed", "s"} {
			if strings.HasSuffix(s, e) && len(s)-len(e) >= 3 {
				w.Forms = append(w.Forms, Form{strings.TrimSuffix(s, e), false})
				break
			}
		}
	}
	return w
}

// Parse retains at most 16 distinct non-service words in query order.
func Parse(query string) []Word {
	out := make([]Word, 0, 16)
	seen := map[string]bool{}
	for _, chunk := range strings.Fields(query) {
		for _, s := range parts(chunk) {
			key := normalized(s)
			if stop[key] || seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, makeWord(s))
			if len(out) == 16 {
				return out
			}
		}
	}
	return out
}

// Match tokenizes the text once and reports which query words occur.
func Match(words []Word, text string) []bool {
	result := make([]bool, len(words))
	text = normalized(text)
	tokens, digitTokens := textTokens(text)
	for i, w := range words {
		if w.Digit {
			for _, f := range w.Forms {
				f.Text = normalized(f.Text)
				if boundaryMatch(text, f) {
					result[i] = true
					break
				}
			}
			if result[i] {
				continue
			}
			result[i] = matchesForms(w.Forms, digitTokens)
			continue
		}
		result[i] = matchesForms(w.Forms, tokens)
	}
	return result
}

func matchesForms(forms []Form, tokens []string) bool {
	for _, token := range tokens {
		for _, f := range forms {
			v := normalized(f.Text)
			if f.Prefix && strings.HasPrefix(token, v) || !f.Prefix && token == v {
				return true
			}
		}
	}
	return false
}

func textTokens(text string) ([]string, []string) {
	tokens, digits := []string{}, []string{}
	var token, chunk strings.Builder
	hasDigit := false
	flushToken := func() {
		if token.Len() > 0 {
			tokens = append(tokens, token.String())
			token.Reset()
		}
	}
	flushChunk := func() {
		if hasDigit {
			if s := trim(chunk.String()); s != "" {
				digits = append(digits, s)
			}
		}
		chunk.Reset()
		hasDigit = false
	}
	for _, r := range text {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			token.WriteRune(r)
		} else {
			flushToken()
		}
		if unicode.IsSpace(r) {
			flushChunk()
			continue
		}
		if unicode.IsControl(r) || r == '"' || r == '\'' || r == '\\' {
			continue
		}
		chunk.WriteRune(r)
		if unicode.IsDigit(r) {
			hasDigit = true
		}
	}
	flushToken()
	flushChunk()
	return tokens, digits
}

func boundaryMatch(text string, f Form) bool {
	for start := 0; start < len(text); {
		at := strings.Index(text[start:], f.Text)
		if at < 0 {
			return false
		}
		at += start
		left := at == 0
		if !left {
			r, _ := utf8.DecodeLastRuneInString(text[:at])
			left = !unicode.IsLetter(r) && !unicode.IsDigit(r)
		}
		end := at + len(f.Text)
		right := f.Prefix || end == len(text)
		if !right {
			r, _ := utf8.DecodeRuneInString(text[end:])
			right = !unicode.IsLetter(r) && !unicode.IsDigit(r)
		}
		if left && right {
			return true
		}
		start = at + len(f.Text)
	}
	return false
}

func quotePG(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}
func quoteFTS(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

// PostgreSQL returns a quoted tsquery expression for one word.
func PostgreSQL(w Word) string {
	forms := make([]string, 0, len(w.Forms)*2)
	for _, f := range w.Forms {
		for _, v := range variants(f.Text) {
			x := quotePG(v)
			if f.Prefix {
				x += ":*"
			}
			forms = append(forms, x)
		}
	}
	return strings.Join(forms, " | ")
}

// FTS5 returns a quoted MATCH expression for one word.
func FTS5(w Word) string {
	forms := make([]string, 0, len(w.Forms)*2)
	for _, f := range w.Forms {
		for _, v := range variants(f.Text) {
			x := quoteFTS(v)
			if f.Prefix {
				x += "*"
			}
			forms = append(forms, x)
		}
	}
	return strings.Join(forms, " OR ")
}

func variants(s string) []string {
	n := normalized(s)
	if n == s {
		return []string{s}
	}
	return []string{s, n}
}
