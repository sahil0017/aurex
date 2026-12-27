package aql

import (
	"fmt"
	"slices"
	"strings"
)

// Truth is three-valued: comparing with a missing value is Unknown, and only
// True selects a row.
type Truth int8

const (
	False   Truth = -1
	Unknown Truth = 0
	True    Truth = 1
)

func truth(b bool) Truth {
	if b {
		return True
	}
	return False
}

// Expr is a WHERE condition.
type Expr interface {
	Eval(field func(string) Value) Truth
	// Walk visits every comparison.
	Walk(func(*Comparison) error) error
	String() string
}

type And struct{ L, R Expr }
type Or struct{ L, R Expr }
type Not struct{ X Expr }

// Comparison tests a field against a value, or another field if Other is set. Op is =, !=,
// <, <=, >, >=, CONTAINS, STARTS WITH, ENDS WITH, LIKE or IS NULL; those on text and
// IS NULL never have another field. With a Sub, the value is what that query finds, and Op
// can also be IN. The query is run first, which leaves the value, or for IN the List.
type Comparison struct {
	Field, Op string
	Value     Value
	Other     string
	Sub       *Find
	List      *List
	Found     bool // Value is what a query found
}

// List is what IN looks through: different values in order. None marks a missing one.
type List struct {
	Values []Value
	None   bool
}

func (l *List) test(v Value) Truth {
	if len(l.Values) == 0 && !l.None {
		return False
	}
	if v.V == nil {
		return Unknown
	}
	if _, found := slices.BinarySearchFunc(l.Values, v, func(a, b Value) int { c, _ := Compare(a, b); return c }); found {
		return True
	}
	if l.None {
		return Unknown
	}
	return False
}

func (e And) Eval(f func(string) Value) Truth { return min(e.L.Eval(f), e.R.Eval(f)) }
func (e Or) Eval(f func(string) Value) Truth  { return max(e.L.Eval(f), e.R.Eval(f)) }
func (e Not) Eval(f func(string) Value) Truth { return -e.X.Eval(f) }

func (e *Comparison) Eval(f func(string) Value) Truth {
	if e.Other != "" {
		return e.TestBoth(f(e.Field), f(e.Other))
	}
	return e.Test(f(e.Field))
}

// TestBoth is Eval for two fields with known values.
func (e *Comparison) TestBoth(v, other Value) Truth {
	c := Comparison{Op: e.Op, Value: other}
	return c.Test(v)
}

// Test is Eval for a field with a known value.
func (e *Comparison) Test(v Value) Truth {
	if e.Op == "IS NULL" {
		return truth(v.V == nil)
	}
	if e.List != nil {
		return e.List.test(v)
	}
	if v.V == nil || e.Value.V == nil {
		return Unknown
	}
	if e.Op == "CONTAINS" || e.Op == "STARTS WITH" || e.Op == "ENDS WITH" {
		a, ok1 := v.V.(string)
		b, ok2 := e.Value.V.(string)
		if !ok1 || !ok2 {
			return Unknown
		}
		al, bl := strings.ToLower(a), strings.ToLower(b)
		switch e.Op {
		case "CONTAINS":
			return truth(strings.Contains(al, bl))
		case "STARTS WITH":
			return truth(strings.HasPrefix(al, bl))
		default:
			return truth(strings.HasSuffix(al, bl))
		}
	}
	if e.Op == "LIKE" {
		a, ok1 := v.V.(string)
		b, ok2 := e.Value.V.(string)
		if !ok1 || !ok2 {
			return Unknown
		}
		return truth(like([]rune(strings.ToLower(a)), []rune(strings.ToLower(b))))
	}
	c, ok := Compare(v, e.Value)
	if !ok {
		return Unknown
	}
	switch e.Op {
	case "=":
		return truth(c == 0)
	case "!=":
		return truth(c != 0)
	case "<":
		return truth(c < 0)
	case "<=":
		return truth(c <= 0)
	case ">":
		return truth(c > 0)
	default:
		return truth(c >= 0)
	}
}

// like matches a whole text with a pattern, in which % stands for any text and _ for one
// character.
func like(s, pattern []rune) bool {
	i, j := 0, 0
	from, after := -1, 0 // where to try again: the last % and what it covers
	for i < len(s) {
		switch {
		case j < len(pattern) && pattern[j] == '%':
			from, after = j, i
			j++
		case j < len(pattern) && (pattern[j] == '_' || pattern[j] == s[i]):
			i++
			j++
		case from >= 0:
			after++
			i, j = after, from+1
		default:
			return false
		}
	}
	for j < len(pattern) && pattern[j] == '%' {
		j++
	}
	return j == len(pattern)
}

func walk2(l, r Expr, fn func(*Comparison) error) error {
	if err := l.Walk(fn); err != nil {
		return err
	}
	return r.Walk(fn)
}

func (e And) Walk(fn func(*Comparison) error) error         { return walk2(e.L, e.R, fn) }
func (e Or) Walk(fn func(*Comparison) error) error          { return walk2(e.L, e.R, fn) }
func (e Not) Walk(fn func(*Comparison) error) error         { return e.X.Walk(fn) }
func (e *Comparison) Walk(fn func(*Comparison) error) error { return fn(e) }

func (e And) String() string { return group(e.L) + " AND " + group(e.R) }
func (e Or) String() string  { return e.L.String() + " OR " + e.R.String() }

func (e Not) String() string {
	if c, ok := e.X.(*Comparison); ok && c.Op == "IS NULL" {
		return PathName(c.Field) + " IS NOT NULL"
	}
	return "NOT (" + e.X.String() + ")"
}

func (e *Comparison) String() string {
	if e.Op == "IS NULL" {
		return PathName(e.Field) + " IS NULL"
	}
	switch {
	case e.Sub != nil:
		return PathName(e.Field) + " " + e.Op + " (SELECT ...)"
	case e.List != nil && e.Op != "IN":
		return PathName(e.Field) + " " + e.Op + " NULL"
	case e.List != nil:
		return fmt.Sprintf("%s IN (%d values)", PathName(e.Field), len(e.List.Values))
	case e.Other != "":
		return PathName(e.Field) + " " + e.Op + " " + PathName(e.Other)
	}
	return PathName(e.Field) + " " + e.Op + " " + e.Value.String()
}

func group(e Expr) string {
	if _, ok := e.(Or); ok {
		return "(" + e.String() + ")"
	}
	return e.String()
}
