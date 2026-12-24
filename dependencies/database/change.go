package database

import (
	"cmp"
	"fmt"
	"reflect"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Change is a value for Update and UpdateOne that the server works out itself,
// from the value that the record has. AddToSet, Pull and Inc make it:
//
//	db.UpdateOne(ctx, "projects", database.C{{Key: "id", Value: id}}, database.D{
//		{Key: "members", Value: database.AddToSet("ada")},
//		{Key: "revision", Value: database.Inc(1)},
//		{Key: "changed_by", Value: me},
//	})
//
// A program that reads a record, changes its list and writes the list back takes
// away what another one has written in between. A Change is part of the one
// statement of the update: of two at the same time both are kept.
//
// A field without a value (NULL, null, absent) counts as an empty list, or as 0.
//
// A Change stands for the value of a field in a D or in a map[string]any. In a
// struct, or beside another value for the same field, it is InvalidArgument. An
// insert or a replacement takes none.
type Change struct {
	op      ChangeOp
	operand any
}

// ChangeOp is what a Change does.
type ChangeOp uint8

const (
	// OpAddToSet puts the operand at the end of a list that does not hold it.
	OpAddToSet ChangeOp = iota + 1
	// OpPull takes the operand out of a list, each time it is there.
	OpPull
	// OpInc adds the operand to a number.
	OpInc
)

// AddToSet puts member at the end of a list, unless the list holds it already.
// The members of the list are strings or numbers, as for Contains.
func AddToSet[T cmp.Ordered](member T) Change { return Change{op: OpAddToSet, operand: member} }

// Pull takes member out of a list, each time it is there. A list that does not
// hold it stays as it is.
func Pull[T cmp.Ordered](member T) Change { return Change{op: OpPull, operand: member} }

// Number is a type that Inc adds.
type Number interface {
	~int | ~int8 | ~int16 | ~int32 | ~int64 |
		~uint | ~uint8 | ~uint16 | ~uint32 | ~uint64 |
		~float32 | ~float64
}

// Inc adds by to a number, and subtracts when by is negative. A fraction is for
// a field that holds fractions: engines differ in what they make of it elsewhere.
func Inc[N Number](by N) Change { return Change{op: OpInc, operand: by} }

// Op returns what the change does. It is for backends.
func (c Change) Op() ChangeOp { return c.op }

// Operand returns the member, or the number to add. It is for backends.
func (c Change) Operand() any { return c.operand }

// String names the change, for example "Inc(1)".
func (c Change) String() string {
	names := [...]string{"Change", "AddToSet", "Pull", "Inc"}
	return fmt.Sprintf("%s(%v)", names[min(int(c.op), len(names)-1)], c.operand)
}

func (c Change) misplaced() error {
	return status.Errorf(codes.InvalidArgument,
		"%s is a value for Update and UpdateOne, for a field of a database.D or a map", c)
}

// MarshalJSON fails: a Change inside another value would be stored as {}.
func (c Change) MarshalJSON() ([]byte, error) { return nil, c.misplaced() }

// MarshalBSONValue fails, for the same reason as MarshalJSON.
func (c Change) MarshalBSONValue() (typ byte, data []byte, err error) { return 0, nil, c.misplaced() }

// CheckUpdate returns InvalidArgument for a document of Update or UpdateOne that
// has a Change where none can be: in a struct, or for a field that the document
// names twice. It is for backends, which call it before anything else.
func CheckUpdate(doc any) error {
	var fields D
	switch doc := doc.(type) {
	case D:
		fields = doc
	case map[string]any:
		for key, value := range doc {
			fields = append(fields, E{Key: key, Value: value})
		}
	default:
		if v := reflect.Indirect(reflect.ValueOf(doc)); v.Kind() == reflect.Struct {
			for _, f := range v.Fields() {
				if !f.CanInterface() {
					continue
				}
				if c, ok := reflect.TypeAssert[Change](f); ok {
					return c.misplaced()
				}
			}
		}
	}
	for i, e := range fields {
		c, ok := e.Value.(Change)
		if !ok {
			continue
		}
		if c.op == 0 {
			return status.Errorf(codes.InvalidArgument, "%s: a Change is made by AddToSet, Pull or Inc", e.Key)
		}
		for j, other := range fields {
			if j != i && other.Key == e.Key {
				return status.Errorf(codes.InvalidArgument, "%s: %s and another value for one field", e.Key, c)
			}
		}
	}
	return nil
}
