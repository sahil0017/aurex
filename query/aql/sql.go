package aql

import (
	"fmt"
	"slices"
	"strings"
)

// SQL statements are read into the same statements as AQL, so both run the same way and
// can be mixed. See docs/sql.md.

const maxJoins = 15

// after are the words that can follow a name in SQL, so are not another name for it.
var after = []string{"AS", "FROM", "JOIN", "INNER", "LEFT", "RIGHT", "FULL", "OUTER", "CROSS", "NATURAL", "ON", "USING", "WHERE",
	"GROUP", "HAVING", "ORDER", "LIMIT", "OFFSET", "UNION", "INTERSECT", "EXCEPT", "FETCH", "FOR", "WINDOW"}

func isLiteral(word string) bool {
	return strings.EqualFold(word, "TRUE") || strings.EqualFold(word, "FALSE") || strings.EqualFold(word, "NULL")
}

// isName reports whether an unquoted name comes next, rather than a word that goes on
// with the statement.
func (p *parser) isName() bool {
	t := p.peek()
	return t.kind == ident && !slices.ContainsFunc(after, func(w string) bool { return strings.EqualFold(w, t.text) })
}

func (p *parser) selectFrom() Find {
	s := Find{Short: true}
	p.named = nil
	s.Distinct = p.word("DISTINCT")
	if !p.word("ALL") && !s.Distinct && p.word("TOP") {
		p.i--
		p.fail("use LIMIT at the end instead of TOP")
	}
	if !p.punct("*") {
		names, named := []string{}, false
		for {
			f := p.valued(func() string {
				f, ok := p.aggregate()
				if !ok {
					f = p.selected()
				}
				return f
			})
			as := ""
			if p.word("AS") || p.isName() || p.peek().kind == str {
				if as = p.name("a name for the result"); strings.HasSuffix(f, PathSep+PathSep) {
					p.i--
					p.fail("* cannot be given a name")
				}
				if _, dup := p.named[as]; dup {
					p.i--
					p.fail("that name is given twice")
				}
				if p.named == nil {
					p.named = map[string]string{}
				}
				p.named[as], named = f, true
			}
			s.Fields, names = append(s.Fields, f), append(names, as)
			if !p.punct(",") {
				break
			}
		}
		if named {
			s.As = names
		}
	} else if p.punct(",") {
		p.i--
		p.fail("* stands alone; write table.* to add to it")
	}
	p.need("FROM")
	p.from(&s, true)
	if t := p.peek(); t.kind == punct && t.text == "," {
		p.fail("write JOIN ... ON to use several tables")
	}
	return s
}

// selected reads a field, or table.* for all of them.
func (p *parser) selected() string {
	s := p.name("* or a field name")
	for p.punct(".") {
		if p.punct("*") {
			return s + PathSep + PathSep
		}
		s += PathSep + p.name("a field name")
	}
	return s
}

// sortedBy reads what to sort by. In SQL it can be the position of a result.
func (p *parser) sortedBy(s *Find, sql bool) string {
	at := p.i
	f := p.sum(p.result)
	if op, _, _, _, _ := SplitCalc(f); op == '#' {
		p.i = at
		return p.position(s, sql)
	}
	return f
}

// position reads the number of one of the results named after SELECT.
func (p *parser) position(s *Find, sql bool) string {
	at := p.i
	if v, ok := p.literal().V.(int64); sql && ok && v >= 1 && v <= int64(len(s.Fields)) &&
		!slices.ContainsFunc(s.Fields, func(f string) bool { return strings.HasSuffix(f, PathSep+PathSep) }) {
		return s.Fields[v-1]
	}
	p.i = at
	p.fail("expected a field, or the position of one of the results named after SELECT")
	return ""
}

// insertValues reads the rest of INSERT INTO table (a, b) VALUES (1, 2), ...
func (p *parser) insertValues(s Insert) Statement {
	names := p.names()
	p.need("VALUES")
	for {
		p.needPunct("(")
		row := make([]Named, 0, len(names))
		for i, n := range names {
			if i > 0 {
				p.needPunct(",")
			}
			row = append(row, Named{n, p.literal()})
		}
		p.needPunct(")")
		if s.Rows = append(s.Rows, row); !p.punct(",") {
			return s
		}
	}
}

// names reads the rest of a list of fields in parentheses.
func (p *parser) names() (out []string) {
	for {
		n := p.name("a field name")
		if slices.Contains(out, n) {
			p.i--
			p.fail("field " + n + " is given twice")
		}
		if out = append(out, n); !p.punct(",") {
			p.needPunct(")")
			return out
		}
	}
}

var sqlTypes = map[string]string{
	"TEXT": "TEXT", "VARCHAR": "TEXT", "CHAR": "TEXT", "STRING": "TEXT",
	"INT": "INT", "INTEGER": "INT", "BIGINT": "INT", "SMALLINT": "INT",
	"FLOAT": "FLOAT", "REAL": "FLOAT", "DOUBLE": "FLOAT",
	"BOOL": "BOOL", "BOOLEAN": "BOOL", "TIMESTAMP": "TIMESTAMP", "TIMESTAMPTZ": "TIMESTAMP", "UUID": "UUID",
	"DECIMAL": "DECIMAL", "NUMERIC": "DECIMAL",
}

// column reads a field as SQL defines it. target is the field a reference names.
func (p *parser) column() (f Field, target string, unique bool, checks []string) {
	f.Name = p.name("a column name")
	at := p.i
	word := strings.ToUpper(p.name("a type"))
	if f.Type = sqlTypes[word]; f.Type == "" {
		p.i = at
		p.fail("expected a type: TEXT, INT, FLOAT, BOOL, TIMESTAMP, UUID or DECIMAL(digits, places)")
	}
	if word == "DOUBLE" {
		p.word("PRECISION")
	}
	if f.Type == "DECIMAL" {
		p.places(&f)
	} else if t := p.peek(); t.kind == punct && t.text == "(" {
		p.fail("sizes are not enforced, so leave them out")
	}
	for {
		switch {
		case p.word("PRIMARY", "KEY"):
			f.PrimaryKey = true
		case p.word("NOT", "NULL"):
			f.NotNull = true
		case p.word("NULL"):
		case p.word("UNIQUE"):
			unique = true
		case f.References == "" && p.word("REFERENCES"):
			target = p.references(&f)
		case f.Default == "" && p.word("DEFAULT"):
			f.Default = p.kept(func() { p.sumNode() })
		case p.word("CHECK"):
			checks = append(checks, p.check())
		case p.word("GENERATED"), p.word("AUTO_INCREMENT"), p.word("AUTOINCREMENT"), p.word("COLLATE"):
			p.i--
			p.fail("this is not in the part of SQL that AUREX has (see docs/sql.md)")
		default:
			return
		}
	}
}

// check reads the condition in CHECK (...).
func (p *parser) check() string {
	p.needPunct("(")
	text := p.kept(func() { p.node() })
	p.needPunct(")")
	return text
}

// references reads the rest of REFERENCES table (field) ON DELETE ...
func (p *parser) references(f *Field) (target string) {
	f.References = p.name("a table name")
	if p.punct("(") {
		target = p.name("a column name")
		p.needPunct(")")
	}
	if p.word("ON", "DELETE") {
		switch {
		case p.word("CASCADE"):
			f.OnRemove = "CASCADE"
		case p.word("SET", "NULL"):
			f.OnRemove = "SET NULL"
		case !p.word("RESTRICT") && !p.word("NO", "ACTION"):
			p.fail("expected RESTRICT, NO ACTION, CASCADE or SET NULL")
		}
	}
	return target
}

// keyFields reads the fields of PRIMARY KEY (a, b), and marks them. It returns nil if there
// is only one, as if that had been written with the field.
func (p *parser) keyFields(fs []Field) []string {
	p.needPunct("(")
	at := p.i
	names := p.names()
	for _, n := range names {
		i := slices.IndexFunc(fs, func(f Field) bool { return f.Name == n })
		if i < 0 {
			p.i = at
			p.fail(fmt.Sprintf("%s is not defined before this", Name(n)))
		}
		fs[i].PrimaryKey = true
	}
	if len(names) == 1 {
		return nil
	}
	return names
}

func (p *parser) createTable() Statement {
	s := CreateCollection{IfMissing: p.word("IF", "NOT", "EXISTS"), Targets: map[string]string{}}
	s.Name = p.name("a table name")
	p.needPunct("(")
	// find returns a column that a constraint names.
	find := func(name string) *Field {
		i := slices.IndexFunc(s.Fields, func(f Field) bool { return f.Name == name })
		if i < 0 {
			p.i--
			p.fail(fmt.Sprintf("column %s is not defined before this", Name(name)))
		}
		return &s.Fields[i]
	}
	one := func() *Field {
		p.needPunct("(")
		f := find(p.name("a column name"))
		if p.punct(",") {
			p.i--
			p.fail("a reference can have only one column here")
		}
		p.needPunct(")")
		return f
	}
	for {
		switch {
		case s.Key == nil && p.word("PRIMARY", "KEY"):
			s.Key = p.keyFields(s.Fields)
		case p.word("FOREIGN", "KEY"):
			f := one()
			p.need("REFERENCES")
			if t := p.references(f); t != "" {
				s.Targets[f.Name] = t
			}
		case p.word("CHECK"):
			s.Checks = append(s.Checks, p.check())
		case p.word("UNIQUE"):
			p.needPunct("(")
			names := p.names()
			for _, n := range names {
				find(n)
			}
			s.Unique = append(s.Unique, names)
		default:
			f, target, unique, checks := p.column()
			s.Checks = append(s.Checks, checks...)
			s.Fields = append(s.Fields, f)
			if target != "" {
				s.Targets[f.Name] = target
			}
			if unique && !f.PrimaryKey {
				s.Unique = append(s.Unique, []string{f.Name})
			}
		}
		if !p.punct(",") {
			break
		}
	}
	p.needPunct(")")
	return s
}

func (p *parser) alterTable() Statement {
	s := AlterCollection{Collection: p.name("a table name")}
	s.What = p.oneOf("ADD", "RENAME", "DROP")
	p.word("COLUMN")
	switch s.What {
	case "ADD":
		at := p.i
		var target string
		var unique bool
		var checks []string
		if s.Field, target, unique, checks = p.column(); unique || target != "" || checks != nil {
			p.i = at
			p.fail("here, use CREATE UNIQUE INDEX instead of UNIQUE, REFERENCES without a column, and no CHECK")
		}
	case "RENAME":
		s.Field.Name = p.name("a column name")
		p.need("TO")
		s.To = p.name("a new column name")
	case "DROP":
		s.Field.Name = p.name("a column name")
	}
	return s
}
