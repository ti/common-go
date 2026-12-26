package config

import (
	"fmt"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

type serviceBlock struct {
	Timeout time.Duration     `json:"timeout" yaml:"timeout"`
	Cache   bool              `json:"cache" yaml:"cache"`
	Retry   bool              `json:"retry,omitempty" yaml:"retry"`
	Names   []string          `json:"names" yaml:"names"`
	Labels  map[string]string `json:"labels" yaml:"labels"`
	Rules   []ruleBlock       `json:"rules" yaml:"rules"`
	Nested  nestedBlock       `json:"nested" yaml:"nested"`
}

type nestedBlock struct {
	A int `json:"a" yaml:"a"`
	B int `json:"b" yaml:"b"`
}

type ruleBlock struct {
	Match string `json:"match" yaml:"match"`
	Limit int    `json:"limit,omitempty" yaml:"limit"`
}

type switchBlock struct {
	On bool `json:"on" yaml:"on"`
}

type defaultsConfig struct {
	Name    string        `json:"name" yaml:"name"`
	Service serviceBlock  `json:"service" yaml:"service"`
	Pointer *serviceBlock `json:"pointer" yaml:"pointer"`
	Switch  switchBlock   `json:"switch" yaml:"switch"`
	Hook    hookBlock     `json:"hook" yaml:"hook"`
}

// hookBlock has a default that JSON does not carry.
type hookBlock struct {
	Addr string `json:"addr" yaml:"addr"`
	Do   func() `json:"-" yaml:"-"`
}

func defaultService() serviceBlock {
	return serviceBlock{
		Timeout: 5 * time.Second,
		Cache:   true,
		Retry:   true,
		Names:   []string{"a", "b"},
		Labels:  map[string]string{"x": "1"},
		Rules:   []ruleBlock{{Match: "/a", Limit: 5}},
		Nested:  nestedBlock{A: 1, B: 2},
	}
}

func newDefaults() *defaultsConfig {
	pointer := defaultService()
	return &defaultsConfig{
		Name: "default", Service: defaultService(), Pointer: &pointer, Switch: switchBlock{On: true},
		Hook: hookBlock{Addr: "default", Do: func() {}},
	}
}

// What a block of the source has counts, also a zero value; what it does not
// have is the default.
func TestBlockIsReadOverItsDefaults(t *testing.T) {
	for _, tt := range []struct {
		name string
		yaml string
		json string
		want func(*defaultsConfig)
	}{
		{"no block", "name: x", `{"name":"x"}`, func(c *defaultsConfig) { c.Name = "x" }},
		{"a key", "service: {timeout: 1s}", `{"service":{"timeout":1000000000}}`,
			func(c *defaultsConfig) { c.Service.Timeout = time.Second }},
		{"a key of a pointer", "pointer: {timeout: 1s}", `{"pointer":{"timeout":1000000000}}`,
			func(c *defaultsConfig) { c.Pointer.Timeout = time.Second }},
		{"zero values", `service: {timeout: 0s, retry: false, nested: {b: 0}}`, `{"service":{"timeout":0,"retry":false,"nested":{"b":0}}}`,
			func(c *defaultsConfig) { c.Service.Timeout, c.Service.Retry, c.Service.Nested.B = 0, false, 0 }},
		{"nothing but zero", "switch: {on: false}", `{"switch":{"on":false}}`, func(c *defaultsConfig) { c.Switch.On = false }},
		{"a list", `service: {names: [c], rules: [{match: /b}]}`, `{"service":{"names":["c"],"rules":[{"match":"/b"}]}}`,
			func(c *defaultsConfig) { c.Service.Names, c.Service.Rules = []string{"c"}, []ruleBlock{{Match: "/b"}} }},
		{"no list", `service: {names: []}`, `{"service":{"names":[]}}`, func(c *defaultsConfig) { c.Service.Names = []string{} }},
		{"a map", `service: {labels: {y: "2"}}`, `{"service":{"labels":{"y":"2"}}}`,
			func(c *defaultsConfig) { c.Service.Labels["y"] = "2" }},
		{"a block with a function", "hook: {addr: x}", `{"hook":{"addr":"x"}}`, func(c *defaultsConfig) { c.Hook.Addr = "x" }},
		{"a block without a value", "service:\npointer:", `{"service":null,"pointer":null}`, func(*defaultsConfig) {}},
	} {
		for extension, source := range map[string]string{".yaml": tt.yaml, ".json": tt.json} {
			t.Run(tt.name+extension, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "config"+extension)
				writeConfig(t, path, source)

				got, want := newDefaults(), newDefaults()
				if err := Init(t.Context(), path, got); err != nil {
					t.Fatal(err)
				}
				tt.want(want)
				RLock()
				defer RUnlock()
				if got.Hook.Do == nil {
					t.Error("the function is gone")
				}
				got.Hook.Do, want.Hook.Do = nil, nil
				if !reflect.DeepEqual(got, want) {
					t.Errorf("got  %s\nwant %s", show(got), show(want))
				}
			})
		}
	}
}

func show(c *defaultsConfig) string {
	return fmt.Sprintf("%+v, pointer %+v", *c, *c.Pointer)
}

// A reload gives what a start would: what is gone from a block is the default
// again, and a zero value counts. A source without content, as one that is
// being written has none for a moment, changes nothing.
func TestReloadOfABlock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	writeConfig(t, path, `{name: "0", service: {cache: false, retry: false, labels: {y: "2"}}, switch: {on: false}}`)
	got := newDefaults()
	if err := Init(t.Context(), path, got); err != nil {
		t.Fatal(err)
	}
	for i, tt := range []struct {
		source string
		want   func(*defaultsConfig)
	}{
		{`service: {timeout: 1s, rules: [{match: /b}]}`, func(c *defaultsConfig) {
			c.Service.Timeout, c.Service.Rules = time.Second, []ruleBlock{{Match: "/b"}}
		}},
		{`service: {rules: [{match: /c}, {match: /d}]}`, func(c *defaultsConfig) {
			c.Service.Rules = []ruleBlock{{Match: "/c"}, {Match: "/d"}}
		}},
		{`switch: {on: false}`, func(c *defaultsConfig) { c.Switch.On = false }},
		{`pointer: {nested: {a: 0}}`, func(c *defaultsConfig) { c.Pointer.Nested.A = 0 }},
	} {
		writeConfig(t, path, "\n")
		// The name says which source has arrived.
		name := fmt.Sprint(i + 1)
		writeConfig(t, path, "name: \""+name+"\"\n"+tt.source)
		want := newDefaults()
		want.Name = name
		tt.want(want)
		want.Hook.Do = nil

		arrived := func() (string, bool) {
			RLock()
			defer RUnlock()
			now := *got
			now.Hook.Do = nil
			return show(&now), reflect.DeepEqual(&now, want)
		}
		deadline := time.Now().Add(10 * time.Second)
		for {
			now, ok := arrived()
			if ok {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("after %q\ngot  %s\nwant %s", tt.source, now, show(want))
			}
			time.Sleep(10 * time.Millisecond)
		}
	}

	writeConfig(t, path, " \n")
	time.Sleep(300 * time.Millisecond)
	RLock()
	defer RUnlock()
	if got.Pointer.Nested.A != 0 {
		t.Errorf("a source without content set the defaults: %s", show(got))
	}
}

// A source that is not there is written with the defaults, and can be read.
func TestSourceThatIsCreated(t *testing.T) {
	type config struct {
		Name  string
		Block struct {
			First string
			List  []string
			Map   map[string]string
			Block *switchBlock
			Last  string
		}
	}
	for _, extension := range []string{".yaml", ".json"} {
		t.Run(extension, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config"+extension)
			var created, read config
			created.Name, created.Block.First, created.Block.Last = "name", "first", "last"
			if err := Init(t.Context(), path, &created); err != nil {
				t.Fatal(err)
			}
			if err := Init(t.Context(), path, &read); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(created, read) {
				t.Errorf("wrote %+v, read %+v", created, read)
			}
		})
	}
}

// A copy shares nothing with the original, also when it has a field that is
// not exported: a block of the source is read into a copy of the defaults.
func TestDeepCopyWithUnexportedFields(t *testing.T) {
	type block struct {
		Labels  map[string]string
		Names   []string
		Pointer *switchBlock
		parsed  string
	}
	original := block{map[string]string{"x": "1"}, []string{"a"}, &switchBlock{On: true}, "parsed"}
	copied := deepCopy(reflect.ValueOf(original)).Interface().(block)
	if !reflect.DeepEqual(copied, original) {
		t.Fatalf("copied %+v from %+v", copied, original)
	}
	copied.Labels["x"], copied.Names[0], copied.Pointer.On = "2", "b", false
	if original.Labels["x"] != "1" || original.Names[0] != "a" || !original.Pointer.On {
		t.Errorf("a change of the copy changed the original: %+v", original)
	}
}
