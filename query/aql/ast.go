// Package aql parses AQL, the Autonomous Query Language. See docs/aql.md.
package aql

import (
	"strings"
	"time"
)

type Statement interface{}

// Details are the optional clauses shared by REMEMBER and REVISE. Nil fields
// were not given.
type Details struct {
	Kind        string
	Confidence  *float64
	Source      *string
	Evidence    []string
	From, Until *time.Time
	Premises    []string    // not nil if DERIVED FROM was given
	Records     []RecordRef // also from DERIVED FROM
	Note        *string
	Embedding   []float32
}

// RecordRef names a record by its primary key, as in customers(42). If that has several
// fields, Key holds a Key.
type RecordRef struct {
	Collection string
	Key        Value
}

func (r RecordRef) String() string { return Name(r.Collection) + "(" + r.Key.String() + ")" }

// PathSep joins the parts of a field reached through references.
const PathSep = "\x00"

// PathName renders a field path, as in customer.name.
func PathName(path string) string {
	if op, a, b, v, ok := SplitCalc(path); ok {
		return calcName(op, a, b, v)
	}
	if fn, of, ok := SplitAggregate(path); ok {
		switch {
		case of == "":
			return fn + "(*)"
		case fn == CountDistinct:
			return "COUNT(DISTINCT " + PathName(of) + ")"
		}
		return fn + "(" + PathName(of) + ")"
	}
	parts := strings.Split(path, PathSep)
	for i, p := range parts {
		parts[i] = Name(p)
	}
	return strings.Join(parts, ".")
}

// Aggregate names a total over a group of records, such as SUM(customer.tier), so that
// it can stand where a field can. No field path starts with PathSep. The path is empty
// for COUNT(*).
func Aggregate(fn, path string) string { return PathSep + fn + PathSep + path }

// SplitAggregate undoes Aggregate. ok is false for a field.
func SplitAggregate(field string) (fn, path string, ok bool) {
	if !strings.HasPrefix(field, PathSep) || IsCalc(field) {
		return "", field, false
	}
	fn, path, _ = strings.Cut(field[1:], PathSep)
	return fn, path, true
}

// EveryField stands for all the fields of a collection in a FIND with this alias.
func EveryField(alias string) string { return alias + PathSep + PathSep }

// CountDistinct is the function of COUNT(DISTINCT field).
const CountDistinct = "COUNT DISTINCT"

type (
	Remember struct {
		Subject, Attribute string
		Many               bool // HAS rather than =
		Value              Value
		Details
	}
	Decide struct {
		Title    string
		Premises []string
		Records  []RecordRef
		Note     *string
	}
	Revise struct {
		ID    string
		Value *Value
		Details
		Reason string
	}
	// Embed gives a claim's present text an embedding.
	Embed struct {
		ID        string
		Embedding []float32
	}
	// EmbedWith names the model that gives claims embeddings, or none if it is empty.
	EmbedWith struct {
		Model, At string
		Again     bool // replace the embeddings there are
	}
	Confirm    struct{ ID, Reason string }
	Validate   struct{ ID string }
	Invalidate struct {
		ID, Reason string
		Wrong      bool
	}
	Recall struct {
		Subject, Attribute string // empty for any
		Matching           string
		Near               []float32 // rank by likeness to this embedding
		NearClaim          string    // or to that of this claim
		NearText           string    // or to what a model makes of this, which sets Near
		Approximate        bool      // NEAR may miss some, to be quicker
		Where              Expr
		ValidAt            *time.Time
		AsOf               *AsOf
		RequireEvidence    bool
		Stale, All         bool
		Budget, Limit      int // 0 for none
	}
	// AsOf is a time or the moment a claim was made.
	AsOf struct {
		Time  *time.Time
		Claim string
	}
	Why struct {
		ID   string
		AsOf *AsOf
	}
	Impact struct {
		ID     string
		Record *RecordRef // instead of ID
	}
	History   struct{ ID string }
	Reconcile struct{ Subject, Attribute, Prefer, Reason string }

	Branch  struct{ Name, From string }
	Merge   struct{ Name, Prefer string } // Prefer is "", "BRANCH" or "TARGET"
	Discard struct{ Name string }
	Use     struct{ What, Name string } // What is BRANCH or AGENT

	Register struct {
		Name      string
		Sandboxed bool
	}
	// CreateToken is for an agent or, if Copy is set, for copying the database, or, if Host
	// is set, for another database to keep tenants here.
	CreateToken struct {
		Agent string
		Copy  bool
		Host  bool
	}
	RevokeTokens struct {
		Agent string
		Copy  bool
		Host  bool
	}
	// LimitAgent replaces an agent's limits. 0 means none.
	LimitAgent struct {
		Agent               string
		Statements, Seconds int   // per minute, and for each statement or transaction
		Space               int64 // bytes
	}
	// CreateTenant makes a tenant here, or on a shard.
	CreateTenant struct{ Name, Shard string }
	// AddShard names another database that can hold tenants, or says where it is now.
	AddShard   struct{ Name, Address string }
	DropShard  struct{ Name string }
	DropTenant struct{ Name string }
	// UseTenant moves the session to a tenant, or out of any if Name is empty.
	UseTenant struct{ Name string }
	// LimitTenant replaces a tenant's limits, which are those of LimitAgent for all its
	// agents together.
	LimitTenant struct {
		Tenant              string
		Statements, Seconds int
		Space               int64
	}
	// Grant allows an agent more, or, if Revoke is set, less.
	Grant struct {
		Agent       string
		Revoke      bool
		All         bool // everything, instead of what follows
		Read, Write bool
		On          []Target
	}
	// Target is what a permission is for: "KNOWLEDGE", "RELATIONS" or, if What is empty, a
	// collection.
	Target struct{ What, Collection string }
	Backup struct{ To string }
	// PruneHistory removes versions of claims that had been replaced by a time.
	PruneHistory struct{ Before time.Time }

	StartAction struct {
		Task, Name string
		Again      bool
	}
	// EndAction says how an action turned out.
	EndAction struct {
		Task, Name, Text string
		Failed           bool
	}

	// Assign creates a task, which any agent may take if Agent is empty.
	Assign struct {
		Title, Agent string
		TaskPlan
	}
	// AlterTask changes what is given. To is another agent, or empty for any.
	AlterTask struct {
		Task string
		To   *string
		TaskPlan
	}
	// TaskPlan says when a task is to be done, and by when. Nil fields were not given.
	TaskPlan struct {
		Priority     *int
		After        []string // tasks to be done before
		Start, Due   *time.Time
		Lease, Every *time.Duration
		Retries      *int
	}
	NextTask    struct{}
	FailTask    struct{ Task, Reason string }
	ReleaseTask struct{ Task string }
	CancelTask  struct{ Task, Reason string }
	RetryTask   struct{ Task string }
	TaskHistory struct{ Task string }

	Resume     struct{ Task string }
	Checkpoint struct{ Task, State string }
	Complete   struct{ Task, Result string }

	// Inspect names what to show. Name is for INSPECT MERGE, and the task in INSPECT ACTIONS.
	Inspect struct{ What, Name string }

	Field struct {
		Name, Type          string
		PrimaryKey, NotNull bool
		References          string // a collection, or empty
		OnRemove            string // "" to refuse, "CASCADE" or "SET NULL"
		// For a DECIMAL, the most digits in all and how many come after the point.
		Digits, Places uint8 `json:",omitempty"`
		// Default is an expression for the value of a record that is not given one.
		Default string `json:",omitempty"`
	}
	CreateCollection struct {
		Name      string
		Fields    []Field
		Unique    [][]string        // each needing a unique index
		Targets   map[string]string // the field that a reference names, by field, if it does
		IfMissing bool
		Checks    []string // conditions that no record may fail
		Key       []string // the fields of the primary key in order, if there are several
	}
	DropCollection struct {
		Name     string
		IfExists bool
	}
	CreateIndex struct {
		Name, Collection string
		Fields           []string
		Unique           bool
	}
	DropIndex struct{ Name, Collection string }
	// Explain shows how a statement would run. Analyze also runs it.
	Explain struct {
		Statement Statement
		Analyze   bool
	}
	// AlterCollection changes one field. What is "ADD", "RENAME" or "DROP".
	AlterCollection struct {
		Collection, What string
		Field            Field  // to add, or with only the name of an existing one
		To               string // the new name
		Fill             *Value // what existing records get in an added field
	}
	Insert struct {
		Collection string
		Rows       [][]Named
	}
	// Named is a field given a value.
	Named struct {
		Name  string
		Value Value
	}
	Find struct {
		Collection string
		Alias      string // another name for it here, or empty
		Joins      []Join
		Fields     []string // empty for all; may be aggregates, or EveryField of a collection
		As         []string // names for the results, or empty; as long as Fields
		Where      Expr
		GroupBy    []string
		Having     Expr
		Order      []Order
		Limit      int
		Offset     int
		Distinct   bool    // return each different result once
		Short      bool    // name results by the last part of their path, as SQL does
		Union      []Union // added to these; Order, Limit and Offset are then for the whole
	}
	// Join adds the records of another collection that meet a condition with those
	// before. Left keeps those that none meets it with.
	Join struct {
		Collection, Alias string // the alias may be empty
		Left              bool
		On                Expr
	}
	Order struct {
		By   string
		At   int // for a Union, the position of the result, instead of By
		Desc bool
	}
	// Union adds the results of another query. Unless All is set, results that are the
	// same as another before them are left out.
	Union struct {
		All  bool
		Find Find
	}
	Update struct {
		Collection string
		Set        map[string]Value
		From       map[string]string // fields to set from another field or a calculation
		Where      Expr              // nil for ALL
	}
	Remove struct {
		Collection string
		Where      Expr // nil for ALL
	}

	Connect struct {
		Src, Dst, Relation string
		Weight             float64 // 0 means default 1.0
		Props              map[string]string
	}
	Disconnect struct {
		Src, Dst, Relation string
	}
	Trace struct {
		From      string
		Relations []string
		Direction string // "", "OUTGOING", "INCOMING", "BOTH"
		Depth     int
		MinWeight float64
		Limit     int
	}
	Path struct {
		From, To  string
		Relations []string
	}

	Begin    struct{ Concurrent bool }
	Commit   struct{}
	Rollback struct{}
	Help     struct{}
)
