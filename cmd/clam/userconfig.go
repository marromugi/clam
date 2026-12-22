package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"clam/host/userdir"
)

// userConfigPath is ~/.clam/config.json.
var userConfigPath = userdir.Config

// origin is the layer a value of the config came from.
type origin int

const (
	fromDefault origin = iota // written in neither file
	fromRepo                  // clam.json
	fromUser                  // ~/.clam/config.json
)

// how is how a field of the user's config is laid over clam.json's, as
// docs/user-config.md tables it.
type how int

const (
	replaced     how = iota // the user's value
	byKey                   // an object, merged by key
	byName                  // a list of objects, merged by their "name"
	appended                // the user's entries after clam.json's
	fieldByField            // an object of fields, each laid over as its own how says
)

type layering struct {
	how    how
	fields map[string]layering // for fieldByField
}

// layerings are how each field of config is laid over, by its name in
// clam.json.
var layerings = map[string]layering{
	"$schema":      {how: replaced},
	"image":        {how: replaced},
	"env":          {how: byKey},
	"pidsMax":      {how: replaced},
	"memoryMiB":    {how: replaced},
	"rules":        {how: appended},
	"presets":      {how: appended},
	"credentials":  {how: byName},
	"repo":         {how: fieldByField, fields: map[string]layering{"host": {how: replaced}, "kind": {how: replaced}, "token": {how: replaced}}},
	"privateHosts": {how: appended},
	"allow":        {how: fieldByField, fields: map[string]layering{"urls": {how: appended}, "hosts": {how: appended}}},
	"mcpServers":   {how: byKey},
	"tools":        {how: appended},
	"gcloud":       {how: fieldByField, fields: map[string]layering{"apis": {how: appended}}},
	"claude": {how: fieldByField, fields: map[string]layering{
		"provider": {how: replaced}, "managedSettings": {how: replaced}, "managedClaudeMd": {how: replaced}, "copyUserConfig": {how: replaced},
	}},
}

// withUserConfig is cf with ~/.clam/config.json laid over it, when there is
// one.
func withUserConfig(cf configFile) (configFile, error) {
	path, err := userConfigPath()
	if err != nil {
		return cf, err
	}
	user, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		cf.origins = origins{}
		if cf.path != "" {
			if err := cf.origins.mark("", cf.raw, layerings, fromRepo); err != nil {
				return cf, fmt.Errorf("%s: %w", cf.path, err)
			}
		}
		return cf, nil
	}
	if err != nil {
		return cf, err
	}
	return layered(cf, path, user)
}

// layered is cf with user, the config at path, laid over it.
func layered(cf configFile, path string, user []byte) (configFile, error) {
	if err := readJSON(bytes.NewReader(user), &config{}); err != nil {
		return cf, fmt.Errorf("%s: %w", path, err)
	}
	base := cf.raw
	if cf.path == "" {
		base = nil
	}
	o := origins{}
	raw, err := layer(base, user, layerings, "", o)
	if err != nil {
		return cf, fmt.Errorf("%s: %w", path, err)
	}
	cf.raw, cf.user, cf.origins = raw, path, o
	return cf, nil
}

// object is b, a JSON object or null, by key; null and nil are empty.
func object(b []byte) (map[string]json.RawMessage, error) {
	m := map[string]json.RawMessage{}
	if len(b) == 0 {
		return m, nil
	}
	var v map[string]json.RawMessage
	if err := json.Unmarshal(b, &v); err != nil {
		return nil, err
	}
	maps.Copy(m, v)
	return m, nil
}

// list is b, a JSON array or null; null and nil are empty.
func list(b []byte) ([]json.RawMessage, error) {
	if len(b) == 0 {
		return nil, nil
	}
	var v []json.RawMessage
	err := json.Unmarshal(b, &v)
	return v, err
}

// fieldOf is the name in ls of key, which Go's encoding/json matches
// whatever its case, and whether ls has it.
func fieldOf(ls map[string]layering, key string) (string, bool) {
	for name := range ls {
		if foldKey(name) == foldKey(key) {
			return name, true
		}
	}
	return "", false
}

// byField is o by the names in ls of its keys; a key ls lacks stays as it
// is, for the reading after to refuse.
func byField(o map[string]json.RawMessage, ls map[string]layering) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	for k, v := range o {
		if name, ok := fieldOf(ls, k); ok {
			k = name
		}
		out[k] = v
	}
	return out
}

// layer is the object user laid over the object base, each field as ls
// says, with the origin of each value under prefix put in o.
func layer(base, user []byte, ls map[string]layering, prefix string, o origins) ([]byte, error) {
	b, err := object(base)
	if err != nil {
		return nil, err
	}
	u, err := object(user)
	if err != nil {
		return nil, err
	}
	b, u = byField(b, ls), byField(u, ls)
	out := map[string]json.RawMessage{}
	for _, name := range slices.Sorted(maps.Keys(b)) {
		if _, over := u[name]; over {
			continue
		}
		out[name] = b[name]
		if l, ok := ls[name]; ok {
			if err := o.markField(prefix+name, b[name], l, fromRepo); err != nil {
				return nil, fmt.Errorf("%s: %w", prefix+name, err)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(u)) {
		l, ok := ls[name]
		if !ok {
			return nil, fmt.Errorf("%q: not a field of clam.json", prefix+name)
		}
		v, err := layerField(b[name], u[name], l, prefix+name, o)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", prefix+name, err)
		}
		out[name] = v
	}
	return json.Marshal(out)
}

// layerField is the field at path, user laid over base as l says.
func layerField(base, user json.RawMessage, l layering, path string, o origins) (json.RawMessage, error) {
	switch l.how {
	case replaced:
		o[path] = fromUser
		if string(bytes.TrimSpace(user)) == "null" {
			o[path] = fromDefault
		}
		return user, nil
	case fieldByField:
		return layer(base, user, l.fields, path+".", o)
	case byKey:
		b, err := object(base)
		if err != nil {
			return nil, err
		}
		u, err := object(user)
		if err != nil {
			return nil, err
		}
		o[path] = fromUser
		o.markKeys(path, b, fromRepo)
		o.markKeys(path, u, fromUser)
		maps.Copy(b, u)
		return json.Marshal(b)
	case byName:
		b, err := list(base)
		if err != nil {
			return nil, err
		}
		u, err := list(user)
		if err != nil {
			return nil, err
		}
		o[path] = fromUser
		if err := o.markNames(path, b, fromRepo); err != nil {
			return nil, err
		}
		if err := o.markNames(path, u, fromUser); err != nil {
			return nil, err
		}
		var names []string
		for _, e := range u {
			name, err := nameOf(e)
			if err != nil {
				return nil, err
			}
			if name != "" && slices.Contains(names, name) {
				return nil, fmt.Errorf("%q: named twice", name)
			}
			names = append(names, name)
			i := slices.IndexFunc(b, func(e json.RawMessage) bool { n, _ := nameOf(e); return name != "" && n == name })
			if i < 0 {
				b = append(b, e)
			} else {
				b[i] = e
			}
		}
		return json.Marshal(b)
	case appended:
		b, err := list(base)
		if err != nil {
			return nil, err
		}
		u, err := list(user)
		if err != nil {
			return nil, err
		}
		o[path] = fromUser
		o.markIndexes(path, b, 0, fromRepo)
		o.markIndexes(path, u, len(b), fromUser)
		return json.Marshal(append(b, u...))
	}
	panic(fmt.Sprintf("layering %d", l.how))
}

// nameOf is the "name" of e, an object, or "" when it has none.
func nameOf(e json.RawMessage) (string, error) {
	o, err := object(e)
	if err != nil {
		return "", err
	}
	for k, v := range o {
		if foldKey(k) == foldKey("name") {
			var name string
			err := json.Unmarshal(v, &name)
			return name, err
		}
	}
	return "", nil
}

// origins are where each value of a config came from, by its path as
// configFile.origin takes it. A value of neither file is not in it.
type origins map[string]origin

// mark puts in o the origin of each value of raw, an object, under prefix.
func (o origins) mark(prefix string, raw []byte, ls map[string]layering, from origin) error {
	obj, err := object(raw)
	if err != nil {
		return err
	}
	for name, v := range byField(obj, ls) {
		if l, ok := ls[name]; ok {
			if err := o.markField(prefix+name, v, l, from); err != nil {
				return err
			}
		}
	}
	return nil
}

// markField puts in o the origin of v, the field at path, and of what is in
// it.
func (o origins) markField(path string, v json.RawMessage, l layering, from origin) error {
	if l.how != fieldByField {
		o[path] = from
	}
	switch l.how {
	case fieldByField:
		return o.mark(path+".", v, l.fields, from)
	case byKey:
		obj, err := object(v)
		if err != nil {
			return err
		}
		o.markKeys(path, obj, from)
	case byName:
		es, err := list(v)
		if err != nil {
			return err
		}
		return o.markNames(path, es, from)
	case appended:
		es, err := list(v)
		if err != nil {
			return err
		}
		o.markIndexes(path, es, 0, from)
	}
	return nil
}

func (o origins) markKeys(path string, obj map[string]json.RawMessage, from origin) {
	for k := range obj {
		o[path+"."+k] = from
	}
}

func (o origins) markNames(path string, es []json.RawMessage, from origin) error {
	for _, e := range es {
		name, err := nameOf(e)
		if err != nil {
			return err
		}
		if name != "" {
			o[path+"."+name] = from
		}
	}
	return nil
}

func (o origins) markIndexes(path string, es []json.RawMessage, first int, from origin) {
	for i := range es {
		o[path+"."+strconv.Itoa(first+i)] = from
	}
}

// origin is where the value of field came from: field is its name in
// clam.json, with the names of the fields it is in before it and a dot
// between, and for an element of a map, of credentials or of a list, its key,
// name or index after the field's: "memoryMiB", "claude.provider",
// "env.LANG", "credentials.github", "rules.3". A map or list is fromUser when
// the user's file wrote it; an object of fields when any of its fields is.
func (cf configFile) origin(field string) origin {
	if from, ok := cf.origins[field]; ok {
		return from
	}
	if !holdsFields(field) {
		return fromDefault
	}
	found := fromDefault
	for path, from := range cf.origins {
		if strings.HasPrefix(path, field+".") {
			found = max(found, from)
		}
	}
	return found
}

// holdsFields reports whether field is one layered field by field, such as
// "claude": the paths under it are its fields', not a key's with a dot in it.
func holdsFields(field string) bool {
	ls := layerings
	for name := range strings.SplitSeq(field, ".") {
		l, ok := ls[name]
		if !ok || l.how != fieldByField {
			return false
		}
		ls = l.fields
	}
	return true
}

// name is how errors name cf: its clam.json, ~/.clam/config.json, or both.
func (cf configFile) name() string {
	switch {
	case cf.path != "" && cf.user != "":
		return cf.path + " + " + cf.user
	case cf.user != "":
		return cf.user
	}
	return cf.path
}

// dirOf is the folder of the file field's value came from, for a path it
// gives relative to it.
func (cf configFile) dirOf(field string) string {
	if cf.origin(field) == fromUser {
		return filepath.Dir(cf.user)
	}
	return filepath.Dir(cf.path)
}
