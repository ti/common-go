package sql

import (
	"net"
	"reflect"
	"testing"
	"time"
)

// On PostgreSQL a list of scalars is an array. Bytes are a slice in Go but a
// text in JSON, and so is a slice that writes itself as one: they stay JSON and
// are read back.
func TestPostgresListsAndBytes(t *testing.T) {
	type record struct {
		Data   []byte   `json:"data"`
		Addr   net.IP   `json:"addr"`
		Labels []string `json:"labels"`
		Ranks  []int64  `json:"ranks"`
	}
	for name, tc := range map[string]struct {
		record record
		want   []string // the columns, in the order of the fields
	}{
		"values": {
			record{Data: []byte("hi"), Addr: net.IPv4(192, 0, 2, 1), Labels: []string{"a", "b"}, Ranks: []int64{1, 2}},
			[]string{`"aGk="`, `"192.0.2.1"`, `{"a","b"}`, `{1,2}`},
		},
		"empty": {
			record{Data: []byte{}, Labels: []string{}, Ranks: []int64{}},
			[]string{`""`, `""`, `{}`, `{}`},
		},
		"nil": {record{}, []string{`null`, `""`, `{}`, `{}`}},
	} {
		t.Run(name, func(t *testing.T) {
			var got record
			exs, _, _ := TransformSQLDocument(&got, false, nil)
			fields := reflect.ValueOf(tc.record)
			for i, want := range tc.want {
				column, err := marshal(schemePostgres, fields.Field(i).Interface())
				if err != nil || string(column) != want {
					t.Errorf("%s: %s, %v; want %s", fields.Type().Field(i).Name, column, err, want)
				}
				*exs[i].Holder.(*string) = string(column)
			}
			if err := decodeExs(schemePostgres, exs, time.UTC); err != nil {
				t.Fatal(err)
			}
			if string(got.Data) != string(tc.record.Data) || !got.Addr.Equal(tc.record.Addr) ||
				len(got.Labels) != len(tc.record.Labels) || len(got.Ranks) != len(tc.record.Ranks) {
				t.Errorf("read back %+v, want %+v", got, tc.record)
			}
		})
	}
}
