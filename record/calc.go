package record

import (
	"fmt"
	"math"
	"strconv"

	"github.com/sahil0017/aurex/query/aql"
)

// typed finds the type of a calculation from those of its fields. Other names are given
// to resolve. The places of a DECIMAL result are those that aql.Arith gives it.
func typed(name string, resolve func(string) (*aql.Field, error)) (*aql.Field, error) {
	op, a, b, v, ok := aql.SplitCalc(name)
	if !ok {
		return resolve(name)
	}
	out := &aql.Field{Name: aql.PathName(name), Type: "INT"}
	if op == '#' {
		if _, ok := v.V.(float64); ok {
			out.Type = "FLOAT"
		}
		return out, nil
	}
	x, err := typed(a, resolve)
	if err != nil {
		return nil, err
	}
	y, err := typed(b, resolve)
	if err != nil {
		return nil, err
	}
	for _, f := range []*aql.Field{x, y} {
		if f.Type != "INT" && f.Type != "FLOAT" && f.Type != "DECIMAL" {
			return nil, fmt.Errorf("%s needs numbers, and %s is %s", out.Name, f.Name, f.Type)
		}
	}
	if op == '%' && (x.Type != "INT" || y.Type != "INT") {
		return nil, fmt.Errorf("%s needs whole numbers", out.Name)
	}
	if x, err = beside(a, x, y); err == nil {
		y, err = beside(b, y, x)
	}
	if err != nil {
		return nil, err
	}
	switch {
	case x.Type == "INT" && y.Type == "INT":
	case x.Type == "FLOAT" || y.Type == "FLOAT" || op == '/':
		out.Type = "FLOAT"
	default:
		out.Type, out.Digits, out.Places = "DECIMAL", aql.MaxDigits, max(x.Places, y.Places)
		if op == '*' {
			if out.Places = x.Places + y.Places; out.Places > aql.MaxDigits {
				return nil, fmt.Errorf("%s would have more than %d digits after the point", out.Name, aql.MaxDigits)
			}
		}
	}
	return out, nil
}

// beside is the type of one side of a calculation: a number such as 1.2 is exact beside a
// DECIMAL.
func beside(name string, f, other *aql.Field) (*aql.Field, error) {
	if d, ok, err := exactly(name, f, other); ok {
		return &aql.Field{Name: f.Name, Type: "DECIMAL", Digits: aql.MaxDigits, Places: d.Places}, err
	}
	return f, nil
}

func exactly(name string, f, other *aql.Field) (d aql.Decimal, ok bool, err error) {
	op, _, _, v, _ := aql.SplitCalc(name)
	if op != '#' || f.Type != "FLOAT" || other.Type != "DECIMAL" {
		return
	}
	d, err = aql.ToDecimal(v)
	return d, true, err
}

type reader[T any] = func(T) (aql.Value, error)

// calculate prepares a calculation on whatever leaf reads fields from.
func calculate[T any](name string, resolve func(string) (*aql.Field, error), leaf func(string) (reader[T], error)) (reader[T], error) {
	op, a, b, v, ok := aql.SplitCalc(name)
	if !ok {
		return leaf(name)
	}
	if op == '#' {
		return func(T) (aql.Value, error) { return v, nil }, nil
	}
	var sides [2]reader[T]
	var kinds [2]*aql.Field
	for i, s := range []string{a, b} {
		var err error
		if kinds[i], err = typed(s, resolve); err != nil {
			return nil, err
		}
		if sides[i], err = calculate(s, resolve, leaf); err != nil {
			return nil, err
		}
	}
	for i, s := range []string{a, b} {
		if d, ok, err := exactly(s, kinds[i], kinds[1-i]); err != nil {
			return nil, err
		} else if ok {
			sides[i] = func(T) (aql.Value, error) { return aql.Value{V: d}, nil }
		}
	}
	x, y := sides[0], sides[1]
	return func(t T) (aql.Value, error) {
		v, err := x(t)
		if err != nil {
			return v, err
		}
		w, err := y(t)
		if err != nil {
			return w, err
		}
		if v, err = aql.Arith(op, v, w); err != nil {
			err = fmt.Errorf("%s: %w", aql.PathName(name), err)
		}
		return v, err
	}, nil
}

// reader reads a field, or a calculation, of a stored record in the present format.
func (l *lookup) reader(name string) (reader[[]byte], error) {
	return calculate(name, l.t.resolve, func(name string) (reader[[]byte], error) {
		p, err := l.path(name)
		if err != nil {
			return nil, err
		}
		return func(b []byte) (aql.Value, error) {
			v, err := l.t.value(b, p.at)
			if err == nil && p.next != nil {
				v, err = p.follow(v)
			}
			return v, err
		}, nil
	})
}

// fit prepares a calculated number to be stored: a DECIMAL is rounded to the places of
// the field.
func fit(f *aql.Field, v aql.Value) (aql.Value, error) {
	if f.Type != "DECIMAL" {
		if d, ok := v.V.(aql.Decimal); ok && f.Type == "FLOAT" {
			v.V = d.Float()
		}
		return v, nil
	}
	switch x := v.V.(type) {
	case aql.Decimal:
		v.V = x.Round(f.Places)
	case float64:
		if math.Abs(x) < 1e18 {
			if d, ok := aql.ParseDecimal(strconv.FormatFloat(x, 'f', int(f.Places), 64)); ok {
				v.V = d
			}
		}
	}
	return v, nil
}
