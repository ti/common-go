package mongo

import (
	"context"
	"slices"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/event"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/x/mongo/driver/drivertest"
	"go.mongodb.org/mongo-driver/v2/x/mongo/driver/xoptions"

	"github.com/ti/common-go/dependencies/database"
)

// MongoDB makes a collection along with its first index. A server that is
// compatible with it may want the collection to be there: then it is created.
func TestEnsureIndexesOfAMissingCollection(t *testing.T) {
	refusal := func(code int, msg string) bson.D {
		return bson.D{{Key: "ok", Value: 0}, {Key: "code", Value: code}, {Key: "errmsg", Value: msg}}
	}
	done := bson.D{{Key: "ok", Value: 1}}
	missing := refusal(9999, "no collection to index")
	exists := refusal(48, "it exists")
	drift := refusal(85, "same name, other options")
	for _, tt := range []struct {
		name     string
		answers  []bson.D
		commands []string
		errs     []string
	}{
		{"the server creates it", []bson.D{done}, []string{"createIndexes"}, nil},
		{"the server wants it", []bson.D{missing, done, done}, []string{"createIndexes", "create", "createIndexes"}, nil},
		{"another replica is faster", []bson.D{missing, exists, done}, []string{"createIndexes", "create", "createIndexes"}, nil},
		{"not allowed", []bson.D{missing, refusal(13, "not authorized")}, []string{"createIndexes", "create"},
			[]string{"no collection to index", "not authorized"}},
		{"an index with other options", []bson.D{drift, exists, drift}, []string{"createIndexes", "create", "createIndexes"},
			[]string{"same name, other options"}},
		{"records with the same value", []bson.D{refusal(11000, "E11000 duplicate key")}, []string{"createIndexes"},
			[]string{"E11000"}},
	} {
		for name, ensure := range map[string]func(context.Context, *Mongo) error{
			"EnsureIndexes": func(ctx context.Context, m *Mongo) error {
				return m.EnsureIndexes(ctx, "notes", database.Index{Fields: []string{"id"}, Unique: true})
			},
			"EnsureIndex": func(ctx context.Context, m *Mongo) error {
				return EnsureIndex(ctx, m.Collection("notes"), &Index{Field: "id", Unique: true})
			},
		} {
			t.Run(tt.name+", "+name, func(t *testing.T) {
				var commands []string
				opts := options.Client().SetMonitor(&event.CommandMonitor{Started: func(_ context.Context, e *event.CommandStartedEvent) {
					commands = append(commands, e.CommandName)
				}})
				if err := xoptions.SetInternalClientOptions(opts, "deployment", drivertest.NewMockDeployment(tt.answers...)); err != nil {
					t.Fatal(err)
				}
				client, err := mongo.Connect(opts)
				if err != nil {
					t.Fatal(err)
				}
				err = ensure(t.Context(), &Mongo{Client: client, defaultDatabase: "test"})
				if !slices.Equal(commands, tt.commands) {
					t.Errorf("sent %v, want %v", commands, tt.commands)
				}
				if tt.errs == nil && err != nil {
					t.Errorf("error %v", err)
				}
				for _, want := range tt.errs {
					if err == nil || !strings.Contains(err.Error(), want) {
						t.Errorf("error %v, want %q in it", err, want)
					}
				}
			})
		}
	}
}
