// Package mongo provide mongo utils
package mongo

import (
	depuri "github.com/ti/common-go/dependencies/uri"

	"context"
	"errors"
	"net/url"
	"reflect"
	"time"

	"github.com/ti/common-go/dependencies/mongo/codecs"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/ti/common-go/dependencies/database"
)

// Mongo the mongo client
type Mongo struct {
	*mongo.Client
	defaultDatabase string
	project         string
	session         *sessionTransaction
	timeout         time.Duration // how long a call may take, 0: that has no limit
}

func init() {
	database.RegisterImplements("mongodb", func(ctx context.Context, u *url.URL) (database.Database, error) {
		m := &Mongo{}
		return m, m.Init(ctx, u)
	})
}

// New client
func New(ctx context.Context, uri string) (*Mongo, error) {
	m := &Mongo{}
	u, err := url.Parse(uri)
	if err != nil {
		return nil, depuri.RedactError(err, uri)
	}
	return m, m.Init(ctx, u)
}

// Init the mongo client
func (m *Mongo) Init(ctx context.Context, u *url.URL) (err error) {
	uri := u.String()
	opts := options.Client().
		ApplyURI(uri).
		SetConnectTimeout(5 * time.Second).
		SetRegistry(codecs.DefaultRegistry).
		SetBSONOptions(&options.BSONOptions{
			UseJSONStructTags:       true,
			ErrorOnInlineDuplicates: true,
			NilMapAsEmpty:           false,
			NilSliceAsEmpty:         true,
			NilByteSliceAsEmpty:     true,
			OmitZeroStruct:          false,
			StringifyMapKeysWithFmt: false,
		})
	m.timeout = timeoutOf(opts)
	mongoClient, err := mongo.Connect(opts)
	if err != nil {
		return errors.New("can not dial mongo " + depuri.Redact(uri) + " - " + err.Error())
	}
	defer func() {
		if err != nil { // nobody has this client, and it would go on asking the server
			ctx, cancel := m.end(context.WithoutCancel(ctx))
			defer cancel()
			_ = mongoClient.Disconnect(ctx)
		}
	}()
	if u.Path == "" {
		err = errors.New("default database not set in mongo uri")
		return err
	}
	if len(u.Path) > 1 {
		defaultDatabase := u.Path[1:]
		pinging, cancel := m.limit(ctx)
		defer cancel()
		err = mongoClient.Database(defaultDatabase).RunCommand(pinging, bson.M{"ping": 1}).Err()
		if err != nil {
			return errors.New("can not ping mongo " + depuri.Redact(uri) + " - " + err.Error())
		}
		if defaultDatabase == "" {
			err = errors.New("mongo default database not set in uri")
			return err
		}
		m.defaultDatabase = defaultDatabase
	}
	m.Client = mongoClient
	return nil
}

// transformData is a record as it is written. One that MongoDB cannot hold, because of
// a number that is too large for example, is InvalidArgument.
func (m *Mongo) transformData(val any, forceDoc bool) (any, error) {
	if v := reflect.ValueOf(val); v.Kind() == reflect.Struct {
		pointer := reflect.New(v.Type()) // the encoder takes the address of a Timestamp
		pointer.Elem().Set(v)
		val = pointer.Interface()
	}
	_, embedded := embeddedFirst(reflect.Indirect(reflect.ValueOf(val)).Type())
	if !forceDoc && !embedded && m.project == "" {
		return val, nil
	}
	doc, err := encodeRecord(val)
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "%T cannot be written: %s", val, err)
	}
	if m.project != "" {
		doc = append(bson.D{{Key: "project", Value: m.project}}, doc...)
	}
	return doc, nil
}

// Collection get Collection
func (m *Mongo) Collection(colName string) *mongo.Collection {
	return m.Database(m.defaultDatabase).Collection(colName)
}

// DefaultDatabase gets the default database
func (m *Mongo) DefaultDatabase() *mongo.Database {
	return m.Database(m.defaultDatabase)
}

// Close disconnects the client. A call that comes later fails with
// mongo.ErrClientDisconnected of the driver, and a second Close does nothing.
//
// The client stays where it is: calls that are under way read it.
func (m *Mongo) Close(ctx context.Context) error {
	if err := m.Disconnect(ctx); !errors.Is(err, mongo.ErrClientDisconnected) {
		return err
	}
	return nil
}
