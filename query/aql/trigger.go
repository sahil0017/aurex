package aql

import (
	"slices"
	"strings"
)

type (
	// CreateTrigger says what to do for each record that a statement adds, changes or
	// removes.
	CreateTrigger struct {
		Name, Collection string
		Before           bool
		On               []string // INSERT, UPDATE or DELETE
		Of               []string // the fields whose change matters, or nil for any
		When             string   // a condition, if not empty
		Do               string   // statements, each ending with ;
		Replace          bool
	}
	DropTrigger struct {
		Name       string
		Collection string // if given
		IfExists   bool
	}
	// SetNew changes the record that is about to be written, in a trigger.
	SetNew struct {
		Field string
		Value Node
	}
)

func (p *parser) createTrigger(replace bool) Statement {
	s := CreateTrigger{Name: p.name("a name for the trigger"), Replace: replace}
	s.Before = p.oneOf("BEFORE", "AFTER") == "BEFORE"
	for {
		on := p.oneOf("INSERT", "UPDATE", "DELETE")
		if slices.Contains(s.On, on) {
			p.i--
			p.fail(on + " is given twice")
		}
		s.On = append(s.On, on)
		if on == "UPDATE" && p.word("OF") {
			for {
				if s.Of = append(s.Of, p.name("a field name")); !p.punct(",") {
					break
				}
			}
		}
		if !p.word("OR") {
			break
		}
	}
	p.need("ON")
	s.Collection = p.name("a collection name")
	if p.word("FOR", "EACH") {
		p.need("ROW")
	}
	if p.word("WHEN") {
		p.needPunct("(")
		s.When = p.kept(func() { p.node() })
		p.needPunct(")")
	}
	p.need("BEGIN")
	s.Do = p.kept(func() { p.triggerBody(s.Before) })
	p.need("END")
	return s
}

// triggerBody reads the statements of a trigger, up to END.
func (p *parser) triggerBody(before bool) (out []Statement) {
	full := p.full
	p.full = true
	defer func() { p.full = full }()
	for {
		at := p.i
		var st Statement
		if before && p.word("SET", "NEW") {
			p.needPunct(".")
			set := SetNew{Field: p.name("a field name")}
			if !p.punct("=") {
				p.fail("expected =")
			}
			set.Value = p.node()
			st = set
		} else {
			st = p.statement()
		}
		ok := false
		switch st.(type) {
		case SetNew, Query:
			ok = true
		case InsertQuery, UpdateQuery, RemoveQuery, Insert, Update, Remove:
			ok = !before
		}
		if !ok {
			p.i = at
			if before {
				p.fail("a trigger that runs BEFORE can only use SET NEW.field = value, and SELECT")
			}
			p.fail("a trigger can only use INSERT, UPDATE, DELETE and SELECT")
		}
		out = append(out, st)
		p.needPunct(";")
		for p.punct(";") {
		}
		if t := p.peek(); t.kind == eof || t.kind == ident && strings.EqualFold(t.text, "END") {
			return out
		}
	}
}

// ReadTrigger reads the statements that a trigger was made with.
func ReadTrigger(text string, before bool) (out []Statement, err error) {
	toks, err := lex(text)
	if err != nil {
		return nil, err
	}
	p := &parser{text: text, toks: toks}
	if _, failed := p.try(func() Statement {
		if out = p.triggerBody(before); p.peek().kind != eof {
			p.fail("expected the end")
		}
		return nil
	}); failed != nil {
		return nil, failed.err
	}
	return out, nil
}

// Unfinished reports whether text ends within CREATE TRIGGER, whose statements end with ;
// before it does.
func Unfinished(text string) bool {
	toks, err := lex(text)
	if err != nil {
		return false
	}
	is := func(i int, w string) bool {
		return i < len(toks) && toks[i].kind == ident && strings.EqualFold(toks[i].text, w)
	}
	ends := func(i int) bool { return toks[i].kind == punct && toks[i].text == ";" }
	within, first := false, true
	for i := range toks {
		if first && is(i, "CREATE") {
			within = is(i+1, "TRIGGER") || is(i+1, "OR") && is(i+2, "REPLACE") && is(i+3, "TRIGGER")
		} else if within && i > 0 && ends(i-1) && is(i, "END") {
			within = false
		}
		first = !within && ends(i)
	}
	return within
}
