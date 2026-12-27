package aql

import "strings"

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

// Comparison tests a field. Op is =, !=, <, <=, >, >=, CONTAINS or IS NULL.
type Comparison struct {
	Field, Op string
	Value     Value
}

func (e And) Eval(f func(string) Value) Truth { return min(e.L.Eval(f), e.R.Eval(f)) }
func (e Or) Eval(f func(string) Value) Truth  { return max(e.L.Eval(f), e.R.Eval(f)) }
func (e Not) Eval(f func(string) Value) Truth { return -e.X.Eval(f) }

func (e *Comparison) Eval(f func(string) Value) Truth { return e.Test(f(e.Field)) }

// Test is Eval for a field with a known value.
func (e *Comparison) Test(v Value) Truth {
	if e.Op == "IS NULL" {
		return truth(v.V == nil)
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
	return PathName(e.Field) + " " + e.Op + " " + e.Value.String()
}

func group(e Expr) string {
	if _, ok := e.(Or); ok {
		return "(" + e.String() + ")"
	}
	return e.String()
}
