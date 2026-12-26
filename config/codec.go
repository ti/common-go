package config

import (
	"bytes"
	"encoding/json"
	"net/url"
	"path"
	"reflect"
	"regexp"
	"sync"

	"gopkg.in/yaml.v3"
)

// codec reads the configuration source for objectbind, and writes one that is
// not there. It differs from objectbind's own codecs in how it reads a block,
// which is a top-level field that is a struct or a pointer to one: over the
// defaults of the block.
//
// objectbind reads the source into an empty struct and hands on, as JSON, what
// is not zero in it. A block is handed on as a whole: with a zero for each key
// that the source does not have, and without the zeros that it does have if
// there is nothing else in the block or the field has omitempty.
type codec struct {
	yaml     bool
	blocks   []int         // the indexes of the fields that are blocks
	defaults reflect.Value // the config as Init was given it
	target   reflect.Value // the config that objectbind fills
	lock     sync.Mutex    // guards target; the lock of the binder
}

func newCodec(configURI string, target reflect.Value, fields []int) *codec {
	c := &codec{defaults: reflect.New(target.Type()).Elem(), target: target}
	// As objectbind chooses: everything that is not YAML is JSON.
	if u, err := url.Parse(configURI); err == nil {
		c.yaml = path.Ext(u.Path) == ".yaml"
	}
	for _, i := range fields {
		// A field with the tag bind has a file of its own.
		if target.Type().Field(i).Tag.Get("bind") == "" && isBlock(target.Field(i)) {
			c.blocks = append(c.blocks, i)
			c.defaults.Field(i).Set(deepCopy(target.Field(i)))
		}
	}
	return c
}

// isBlock reports whether v is read over its defaults. The defaults have to be
// the same after JSON has carried them; a block with a function, for example,
// is left to objectbind.
func isBlock(v reflect.Value) bool {
	if reflect.Indirect(v).Kind() != reflect.Struct {
		return false
	}
	data, err := json.Marshal(v.Interface())
	if err != nil {
		return false
	}
	carried := reflect.New(v.Type())
	carried.Elem().Set(deepCopy(v))
	return json.Unmarshal(data, carried.Interface()) == nil &&
		reflect.DeepEqual(v.Interface(), carried.Elem().Interface())
}

// String is the extension of a source that has none.
func (c *codec) String() string {
	if c.yaml {
		return "yaml"
	}
	return "json"
}

func (c *codec) Unmarshal(data []byte, v any) error {
	// Another type is the file of a single field. A source that is empty is
	// one that is being written: objectbind changes nothing then.
	if reflect.TypeOf(v) != reflect.PointerTo(c.target.Type()) || len(bytes.TrimSpace(data)) == 0 {
		return c.decode(data, v)
	}
	config := reflect.ValueOf(v).Elem()
	for _, i := range c.blocks {
		config.Field(i).Set(deepCopy(c.defaults.Field(i)))
	}
	if err := c.decode(data, v); err != nil {
		return err
	}
	if !c.yaml {
		// encoding/json reads the elements of a list over those that are there,
		// so the lists are taken from a config that had none.
		fresh := reflect.New(c.target.Type())
		if err := c.decode(data, fresh.Interface()); err != nil {
			return err
		}
		setLists(config, fresh.Elem())
	}
	c.lock.Lock()
	defer c.lock.Unlock()
	for _, i := range c.blocks {
		block := config.Field(i)
		if block.Kind() == reflect.Pointer && block.IsNil() { // a key without a value
			block.Set(deepCopy(c.defaults.Field(i)))
		}
		// objectbind hands on the block too, but not each of its zeros.
		c.target.Field(i).Set(deepCopy(block))
	}
	return nil
}

func (c *codec) decode(data []byte, v any) error {
	if c.yaml {
		return yaml.Unmarshal(data, v)
	}
	return json.Unmarshal(data, v)
}

// setLists gives v the lists that from has.
func setLists(v, from reflect.Value) {
	switch v.Kind() {
	case reflect.Slice:
		if !from.IsNil() {
			v.Set(from)
		}
	case reflect.Pointer:
		if !v.IsNil() && !from.IsNil() {
			setLists(v.Elem(), from.Elem())
		}
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				setLists(v.Field(i), from.Field(i))
			}
		}
	default:
	}
}

// Marshal writes a source that is not there, with the defaults in it.
func (c *codec) Marshal(v any) ([]byte, error) {
	if !c.yaml {
		return json.MarshalIndent(v, "", "\t")
	}
	data, err := yaml.Marshal(v)
	return noEntries.ReplaceAll(data, nil), err
}

// noEntries are the lines of a list or a map without entries.
var noEntries = regexp.MustCompile(`(?m)^.*: (\[\]|\{\})\n`)
