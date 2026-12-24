package mock

import (
	"reflect"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/ti/common-go/dependencies/database"
)

// apply writes into row what an update sets: a value as it is, and what a server
// makes of a [database.Change].
func apply(row, set map[string]any) error {
	for field, value := range set {
		if change, ok := value.(database.Change); ok {
			var err error
			if value, err = changed(field, row[field], change); err != nil {
				return err
			}
		}
		row[field] = value
	}
	return nil
}

// changed is what comes out of a change of value. The list that is stored stays
// as it is: the snapshot of a transaction has the same one.
func changed(field string, value any, change database.Change) (any, error) {
	refused := status.Errorf(codes.InvalidArgument, "mock: %s: %s does not fit a field that holds %v", field, change, value)
	if strings.ContainsAny(field, ".[") {
		return nil, status.Errorf(codes.InvalidArgument, "mock: %s: %s is for a whole field", field, change)
	}
	have, operand := scalar(value), reflect.ValueOf(change.Operand())
	switch change.Op() {
	case database.OpInc:
		if !have.IsValid() {
			return change.Operand(), nil
		}
		a, ok := toFloat(have)
		if !ok {
			return nil, refused
		}
		b, _ := toFloat(operand)
		sum := reflect.ValueOf(a + b)
		if !have.CanFloat() && !operand.CanFloat() {
			sum = reflect.ValueOf(toInt(have) + toInt(operand)) // exact beyond 2^53
		}
		out, ok := exactly(sum, have.Type())
		if !ok {
			return nil, refused // a fraction, or out of range
		}
		return out.Interface(), nil
	case database.OpAddToSet, database.OpPull:
		if !have.IsValid() {
			have = reflect.Zero(reflect.SliceOf(operand.Type()))
		}
		if have.Kind() != reflect.Slice {
			return nil, refused
		}
		member, ok := exactly(operand, have.Type().Elem())
		if !ok {
			return nil, refused
		}
		list, there := reflect.MakeSlice(have.Type(), 0, have.Len()+1), false
		for i := range have.Len() {
			if valuesEqual(have.Index(i).Interface(), change.Operand()) {
				there = true
				if change.Op() == database.OpPull {
					continue
				}
			}
			list = reflect.Append(list, have.Index(i))
		}
		if change.Op() == database.OpAddToSet && !there {
			list = reflect.Append(list, member)
		}
		return list.Interface(), nil
	default:
		return nil, refused
	}
}

// exactly is v as a value of type t, and whether that is still the same value.
func exactly(v reflect.Value, t reflect.Type) (reflect.Value, bool) {
	if !v.CanConvert(t) {
		return v, false
	}
	out := v.Convert(t)
	return out, valuesEqual(out.Interface(), v.Interface())
}

func toInt(v reflect.Value) int64 {
	if v.CanUint() {
		return int64(v.Uint()) //nolint:gosec // a counter of a test
	}
	return v.Int()
}
