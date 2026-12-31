package dependencies

import (
	"context"
	"errors"
	"strings"
	"testing"

	"google.golang.org/grpc"

	"github.com/ti/common-go/dependencies/broker"
	"github.com/ti/common-go/dependencies/database"
	"github.com/ti/common-go/dependencies/database/mock"
	dephttp "github.com/ti/common-go/dependencies/http"
	"github.com/ti/common-go/dependencies/mqlru"
	"github.com/ti/common-go/dependencies/oidc"
	"github.com/ti/common-go/dependencies/sql"
	"github.com/ti/common-go/dependencies/uri"
	"github.com/ti/common-go/grpcmux"
)

// An address that cannot be parsed has the password in it, and the parser of
// net/url quotes the whole address. "%zz" is what a password with a "%" looks
// like to it when nobody has escaped it.
func TestAddressThatIsNoneKeepsItsPassword(t *testing.T) {
	const secret = "S3cretPw"
	of := func(scheme string) string { return scheme + "://user:" + secret + "%zz@host:1/db" }
	for name, open := range map[string]func(ctx context.Context) error{
		"database.New": func(ctx context.Context) error { _, err := database.New(ctx, of("mysql")); return err },
		"sql.New":      func(ctx context.Context) error { _, err := sql.New(ctx, of("postgres")); return err },
		"mock.New":     func(ctx context.Context) error { _, err := mock.New(ctx, of("mock")); return err },
		"broker.New":   func(ctx context.Context) error { _, err := broker.New(ctx, of("kafka")); return err },
		"mqlru.New":    func(ctx context.Context) error { _, err := mqlru.New(ctx, of("kafka")); return err },
		"http.New":     func(ctx context.Context) error { _, err := dephttp.New(ctx, of("http")); return err },
		"http.New, its proxy": func(ctx context.Context) error {
			_, err := dephttp.New(ctx, "http://host?proxy=http%3A%2F%2Fuser%3A"+secret+"%25zz%40proxy")
			return err
		},
		"oidc.ParseURI":         func(context.Context) error { _, err := oidc.ParseURI(of("oidc")); return err },
		"grpcmux.NewClientConn": func(ctx context.Context) error { _, err := grpcmux.NewClientConn(ctx, of("dns")); return err },
		"grpcmux.NewClient": func(ctx context.Context) error {
			_, err := grpcmux.NewClient(ctx, of("dns"), func(grpc.ClientConnInterface) any { return nil })
			return err
		},
	} {
		err := open(t.Context())
		if err == nil || strings.Contains(err.Error(), secret) {
			t.Errorf("%s: %v, want an error without the password", name, err)
		}
		if !errors.Is(err, uri.ErrInvalid) {
			t.Errorf("%s: %v does not say that the address is none", name, err)
		}
	}
	if _, err := oidc.ParseURI(of("oidc")); !errors.Is(err, oidc.ErrInvalidURI) {
		t.Errorf("oidc.ParseURI: %v, want ErrInvalidURI", err)
	}
}
