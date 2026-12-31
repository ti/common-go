package jsonerror

import (
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	pbhealth "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/protobuf/encoding/protojson"
)

func TestUnquoted(t *testing.T) {
	type record struct {
		N    int       `json:"n"`
		Text int       `json:"text,string"`
		At   time.Time `json:"at"`
	}
	const secret = "271828"
	for _, tc := range []struct{ in, want string }{
		{`{"n":"` + secret + `"}`, "json: cannot unmarshal string into Go struct field record.n of type int"},
		{`{"n":` + secret + `.5}`, "json: cannot unmarshal number into Go struct field record.n of type int"},
		{`{"text":"x` + secret + `"}`, ""},
		{`{"at":"` + secret + `"}`, "invalid value"},
		{`<` + secret, "invalid character '<' looking for beginning of value"},
		{`{"n":` + secret, "unexpected end of JSON input"},
	} {
		err := json.Unmarshal([]byte(tc.in), new(record))
		got := Unquoted(err)
		if err == nil || !errors.Is(got, err) {
			t.Fatalf("%s: %v does not wrap %v", tc.in, got, err)
		}
		if strings.Contains(got.Error(), secret) || (tc.want != "" && got.Error() != tc.want) {
			t.Errorf("%s: %q, want %q", tc.in, got, tc.want)
		}
	}
	err := protojson.Unmarshal([]byte(`{"status":"`+secret+`"}`), new(pbhealth.HealthCheckResponse))
	if got := Unquoted(err); got.Error() != "invalid value (line 1:11)" {
		t.Errorf("protojson: %q", got)
	}
	if got := Unquoted(io.ErrUnexpectedEOF); !errors.Is(got, io.ErrUnexpectedEOF) {
		t.Errorf("%v is lost", io.ErrUnexpectedEOF)
	}
	if Unquoted(nil) != nil {
		t.Error("nil becomes an error")
	}
}
