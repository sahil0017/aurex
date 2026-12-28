package aql

import (
	"fmt"
	"math"
	"strings"
	"unicode"
	"unicode/utf8"
)

type kind uint8

const (
	eof kind = iota
	ident
	str
	number
	punct
	param    // $name; none are left once their values are put in
	constant // the value TRUE, FALSE or NULL, from a parameter
	list     // an embedding, from the parameter named
)

type token struct {
	text string // unquoted for strings
	pos  int32
	kind kind
}

func isWord(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }

// wordByte marks the ASCII characters of words.
var wordByte = func() (t [256]bool) {
	for c := range utf8.RuneSelf {
		t[c] = isWord(rune(c))
	}
	return
}()

// wordEnd returns where the word containing s[i:] ends. Hyphens may join words, as
// in research-01.
func wordEnd(s string, i int) int {
	word := func(i int) int { // the size of the word character at i, or 0
		if i >= len(s) {
			return 0
		}
		if s[i] < utf8.RuneSelf {
			if wordByte[s[i]] {
				return 1
			}
			return 0
		}
		if c, n := utf8.DecodeRuneInString(s[i:]); isWord(c) {
			return n
		}
		return 0
	}
	for {
		for i < len(s) && wordByte[s[i]] {
			i++
		}
		if n := word(i); n > 0 {
			i += n
		} else if i < len(s) && s[i] == '-' && word(i+1) > 0 {
			i++
		} else {
			return i
		}
	}
}

func digit(c byte) bool { return c >= '0' && c <= '9' }

// lex splits text into tokens, ending with an eof token.
func lex(s string) ([]token, error) { return lexInto(make([]token, 0, len(s)/3+4), s) }

// lexInto is lex using the space of out.
func lexInto(out []token, s string) ([]token, error) {
	if len(s) > math.MaxInt32 {
		return nil, fmt.Errorf("text is too long")
	}
	if !utf8.ValidString(s) || strings.IndexByte(s, 0) >= 0 {
		return nil, fmt.Errorf("text must be valid UTF-8 without NUL characters")
	}
	out = out[:0]
	for i := 0; i < len(s); {
		start := i
		c, size := rune(s[i]), 1
		if c >= utf8.RuneSelf {
			c, size = utf8.DecodeRuneInString(s[i:])
		}
		switch {
		case c == ' ' || c == '\n':
			i++
		case c < utf8.RuneSelf && wordByte[c] && !digit(byte(c)):
			i = wordEnd(s, i)
			out = append(out, token{s[start:i], int32(start), ident})
		case c == '"' || c == '\'':
			i++
			n := strings.IndexByte(s[i:], byte(c))
			if n < 0 {
				return nil, errAt(s, start, "string is not closed")
			}
			text := s[i : i+n]
			i += n + 1
			if i < len(s) && s[i] == byte(c) { // a doubled quote stands for one
				var b strings.Builder
				b.WriteString(text)
				for i < len(s) && s[i] == byte(c) {
					n := strings.IndexByte(s[i+1:], byte(c))
					if n < 0 {
						return nil, errAt(s, start, "string is not closed")
					}
					b.WriteString(s[i : i+1+n])
					i += n + 2
				}
				text = b.String()
			}
			out = append(out, token{text, int32(start), str})
		case digit(byte(c)) && c < utf8.RuneSelf || c == '-' && i+1 < len(s) && digit(s[i+1]):
			whole := true
			for i++; i < len(s); i++ {
				d := s[i]
				if digit(d) {
					continue
				}
				if !(d == '.' || d == 'e' || d == 'E' ||
					(d == '-' || d == '+') && (s[i-1] == 'e' || s[i-1] == 'E')) {
					break
				}
				whole = false
			}
			if i < len(s) && (wordByte[s[i]] || s[i] >= utf8.RuneSelf && wordEnd(s, i) > i) {
				return nil, errAt(s, start, "malformed number; quote names that start with a digit")
			}
			if !whole || i-start > 18 { // otherwise it is sure to fit
				if _, err := parseNumber(s[start:i]); err != nil {
					return nil, errAt(s, start, "malformed or out-of-range number")
				}
			}
			out = append(out, token{s[start:i], int32(start), number})
		case unicode.IsSpace(c):
			i += size
		case c == '$' && paramEnd(s, i+1) > i+1:
			i = paramEnd(s, i+1)
			out = append(out, token{s[start+1 : i], int32(start), param})
		case strings.HasPrefix(s[i:], "--"):
			if n := strings.IndexByte(s[i:], '\n'); n >= 0 {
				i += n
			} else {
				i = len(s)
			}
		case strings.HasPrefix(s[i:], "/*"):
			end := strings.Index(s[i+2:], "*/")
			if end < 0 {
				return nil, errAt(s, start, "block comment is not closed")
			}
			i += 2 + end + 2
		case isWord(c):
			i = wordEnd(s, i)
			out = append(out, token{s[start:i], int32(start), ident})
		default:
			n := 1
			if i+1 < len(s) {
				switch s[i : i+2] {
				case "!=", "<>", "<=", ">=", "||":
					n = 2
				}
			}
			if n == 1 && (c >= utf8.RuneSelf || strings.IndexByte("=<>(){}[],;:.*+-/%", byte(c)) < 0) {
				return nil, errAt(s, i, fmt.Sprintf("unexpected %q", string(c)))
			}
			i += n
			out = append(out, token{s[start:i], int32(start), punct})
		}
	}
	return append(out, token{"", int32(len(s)), eof}), nil
}

func errAt(s string, pos int, msg string) error {
	line := 1 + strings.Count(s[:pos], "\n")
	col := 1 + utf8.RuneCountInString(s[strings.LastIndexByte(s[:pos], '\n')+1:pos])
	return fmt.Errorf("line %d, column %d: %s", line, col, msg)
}
