package database

import (
	"fmt"
	"reflect"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Transaction a Transaction interface
type Transaction interface {
	Rollback() error
	Commit() error
}

// E element the kv value
type E struct {
	Key   string
	Value any
}

// D the documents
type D []E

// CE the condition elements
type CE struct {
	Key   string
	Value any
	C     Condition
}

// C the conditions
type C []CE

// String print the condition as string
func (c C) String() (result string) {
	for _, v := range c {
		result += fmt.Sprintf("[%s %v %v]", v.Key, v.C, v.Value)
	}
	return
}

// Condition the condition
type Condition uint8

// Condition
const (
	// Eq =. With nil it finds the records that have no value in the field.
	Eq Condition = iota
	// Ne !=. With nil it finds the records that have a value in the field.
	Ne
	// Lt <
	Lt
	// Lte <=
	Lte
	// Gt >
	Gt
	// Gte >=
	Gte
	// In [a,b,c]
	In
	// Nin Not in [a,b,c]
	Nin
	// Contains: the field is an array that holds the value, for example
	// {Key: "labels", Value: "work", C: Contains}. Arrays are native arrays
	// on PostgreSQL (text[], ...), JSON on MySQL and SQLite, arrays in MongoDB.
	Contains
	// anyOf: at least one of the alternatives holds. AnyOf makes it, and
	// Alternatives reads it.
	anyOf
	// ContainsAll: the field is an array that holds each value of a slice. An
	// empty slice asks for nothing, so every record has it.
	ContainsAll
	// ContainsAny: the field is an array that holds at least one value of a
	// slice. Of an empty slice there is none, so no record has it.
	ContainsAny
)

// alternatives is the value of an anyOf element. The type is not exported, so
// that only AnyOf makes such an element and no filter from outside is one.
type alternatives []C

// AnyOf is the condition that at least one of the alternatives holds. Each of
// them is a list of conditions, which must hold together:
//
//	database.C{
//		{Key: "status", Value: "open"},
//		database.AnyOf(
//			database.C{{Key: "assignee", Value: me}},
//			database.C{{Key: "team", Value: teams, C: database.In}, {Key: "assignee", Value: "nobody"}},
//		),
//	}
//
// It never comes to mean "every record": an alternative without a condition is
// left out, and without an alternative nothing matches, as for In with an empty
// list. A filter made of parts, of which one turns out empty, stays a filter.
func AnyOf(alternative ...C) CE {
	kept := make(alternatives, 0, len(alternative))
	for _, c := range alternative {
		if len(c) > 0 {
			kept = append(kept, c)
		}
	}
	return CE{Value: kept, C: anyOf}
}

// Alternatives returns the alternatives of an element made by AnyOf, and false
// for every other element. It is for backends: none of the lists is empty, and
// when there is no list, nothing matches.
func (e CE) Alternatives() ([]C, bool) {
	list, ok := e.Value.(alternatives)
	return list, ok && e.C == anyOf
}

// Members returns the values that a ContainsAll or ContainsAny element asks for.
// It is for backends. What is no slice is InvalidArgument, and so is a nil among
// the values, which the engines do not agree about.
func (e CE) Members() ([]any, error) {
	list := reflect.ValueOf(e.Value)
	if kind := list.Kind(); kind != reflect.Slice && kind != reflect.Array {
		return nil, status.Errorf(codes.InvalidArgument, "condition on %s: ContainsAll and ContainsAny need a slice", e.Key)
	}
	members := make([]any, list.Len())
	for i := range members {
		member := list.Index(i)
		if members[i] = member.Interface(); members[i] == nil || member.Kind() == reflect.Pointer && member.IsNil() {
			return nil, status.Errorf(codes.InvalidArgument, "condition on %s: member %d is nil", e.Key, i)
		}
	}
	return members, nil
}

// BulkError error for bulk update
type BulkError struct {
	Elements []*BulkElement
	Err      error
}

// Error the implement for error
func (e *BulkError) Error() string {
	if e.Err != nil {
		return e.Err.Error()
	}
	if len(e.Elements) == 0 {
		return "bulk write failed"
	}
	return fmt.Sprintf("%d records failed, the first at index %d: %s", len(e.Elements), e.Elements[0].Index, e.Elements[0].Message)
}

// BulkElement bulk element for insert
type BulkElement struct {
	Index   int
	Message string
}
