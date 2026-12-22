package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"clam/host/mcp"
	"clam/host/provider/github"
	"clam/host/provider/gitlab"
	"clam/host/provider/googlecloud"
	"clam/policy"
)

var unionType = reflect.TypeFor[union]()

// schemaMaker makes a JSON Schema, draft-07, from Go types: their JSON
// fields, with what each field's own checks say of its shape.
type schemaMaker struct {
	defs map[string]any
	// omit are fields the reader refuses, as "Type.field".
	omit map[string]bool
	// fields are keywords added to a field's schema, as "Type.field".
	fields map[string]map[string]any
	// types are keywords added to a named struct's schema.
	types map[string]map[string]any
}

type obj = map[string]any

func (m *schemaMaker) of(t reflect.Type) obj {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if reflect.PointerTo(t).Implements(unionType) {
		return m.union(t)
	}
	switch t.Kind() {
	case reflect.String:
		if t == reflect.TypeFor[policy.Kind]() {
			return obj{"enum": policy.Kinds()}
		}
		return obj{"type": "string"}
	case reflect.Int:
		return obj{"type": "integer"}
	case reflect.Bool:
		return obj{"type": "boolean"}
	case reflect.Slice:
		return obj{"type": "array", "items": m.of(t.Elem())}
	case reflect.Map:
		return obj{"type": "object", "additionalProperties": m.of(t.Elem())}
	case reflect.Struct:
		if t.Name() == "" {
			return m.object(t)
		}
		if _, ok := m.defs[t.Name()]; !ok {
			m.defs[t.Name()] = nil
			m.defs[t.Name()] = m.object(t)
		}
		return obj{"$ref": "#/definitions/" + t.Name()}
	}
	panic(fmt.Sprintf("no schema for %s", t))
}

// object is a struct's schema: its JSON fields, embedded ones flattened, and
// no others.
func (m *schemaMaker) object(t reflect.Type) obj {
	props := obj{}
	var walk func(t reflect.Type)
	walk = func(t reflect.Type) {
		for f := range t.Fields() {
			if f.Anonymous {
				walk(f.Type)
				continue
			}
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			key := t.Name() + "." + name
			if !f.IsExported() || name == "" || name == "-" || m.omit[key] {
				continue
			}
			s := m.of(f.Type)
			if extra := m.fields[key]; extra != nil {
				s = merge(s, extra)
			}
			props[name] = s
		}
	}
	walk(t)
	s := obj{"type": "object", "properties": props, "additionalProperties": false}
	if extra := m.types[t.Name()]; extra != nil {
		s = merge(s, extra)
	}
	return s
}

// union is a schema in which "type" picks the kind, by if and then: an editor
// then names the field the kind does not have, where oneOf would say only
// that no kind matched.
func (m *schemaMaker) union(t reflect.Type) obj {
	kinds := reflect.New(t).Interface().(union).kinds()
	names := slices.Sorted(maps.Keys(kinds))
	var all []any
	for _, k := range names {
		kt := reflect.TypeOf(kinds[k]).Elem()
		ref := m.of(kt)
		m.defs[kt.Name()] = merge(m.defs[kt.Name()].(obj), obj{"properties": obj{"type": obj{"const": k}}})
		all = append(all, obj{
			"if":   obj{"properties": obj{"type": obj{"const": k}}, "required": []string{"type"}},
			"then": ref,
		})
	}
	return obj{"type": "object", "required": []string{"type"}, "properties": obj{"type": obj{"enum": names}}, "allOf": all}
}

// merge is a with b's keywords; objects of both are merged.
func merge(a, b obj) obj {
	out := maps.Clone(a)
	for k, v := range b {
		if av, ok := out[k].(obj); ok {
			if bv, ok := v.(obj); ok {
				out[k] = merge(av, bv)
				continue
			}
		}
		out[k] = v
	}
	return out
}

// ruleFields are the shape a Rule's and a Credential's own checks want.
var ruleFields = map[string]map[string]any{
	"Rule.scheme":       {"enum": []string{"https", "http"}},
	"Rule.host":         {"pattern": "^[^A-Z]+$"},
	"Rule.methods":      {"minItems": 1, "items": obj{"pattern": "^[^a-z]+$"}},
	"Rule.pathPrefix":   {"pattern": "^/"},
	"Rule.resultLinks":  {"items": obj{"pattern": policy.ResultLinksPattern}},
	"Rule.tools":        {"items": obj{"minLength": 1}},
	"Credential.name":   {"minLength": 1},
	"Credential.host":   {"pattern": "^[^A-Z]+$"},
	"Credential.user":   {"pattern": "^[^:]+$"},
	"Credential.header": {"pattern": policy.HeaderNamePattern},
}

var ruleTypes = map[string]map[string]any{
	"Rule": {"required": []string{"host", "methods", "pathPrefix"}},
}

// hostName is policy.HostName: HostPattern, and not digits and dots alone,
// which the pattern also matches.
var hostName = obj{"pattern": policy.HostPattern, "not": obj{"pattern": "^[0-9.]+$"}}

// configSchemaOf is clam.json's schema, made from config.
func configSchemaOf() obj {
	fields := maps.Clone(ruleFields)
	for k, v := range map[string]map[string]any{
		"config.mcpServers":            {"propertyNames": obj{"pattern": mcp.NamePattern}},
		"config.env":                   {"propertyNames": obj{"pattern": "^[^=\\x00]+$"}},
		"presetUse.name":               {"enum": presetNames()},
		"gcloudConfig.apis":            {"items": obj{"pattern": googlecloud.APIPattern, "not": obj{"enum": googlecloud.MakesSecrets()}}, "uniqueItems": true, "minItems": 1},
		"config.tools":                 {"items": obj{"enum": toolNames()}, "uniqueItems": true},
		"httpServer.url":               {"pattern": "^https://"},
		"stdioServer.command":          {"minLength": 1},
		"mcpToken.fromEnv":             {"minLength": 1},
		"fromEnv.fromEnv":              {"minLength": 1},
		"envCredential.fromEnv":        {"minLength": 1},
		"mcpToken.header":              {"pattern": policy.HeaderNamePattern},
		"config.privateHosts":          {"items": hostName},
		"repoConfig.host":              hostName,
		"repoConfig.kind":              {"enum": slices.Sorted(maps.Keys(repoKinds))},
		"repoToken.fromEnv":            {"minLength": 1},
		"repoToken.from":               {"enum": repoTokenFrom},
		"claudeConfig.managedSettings": {"minLength": 1},
		"claudeConfig.managedClaudeMd": {"minLength": 1},
		"gatewayProvider.baseUrl":      {"pattern": "^https://[a-z0-9.-]+(/[^?#%]*)?$"},
		"gatewayProvider.header":       {"pattern": policy.HeaderNamePattern},
		"gatewayToken.fromEnv":         {"minLength": 1},
		"gatewayToken.from":            {"enum": gatewayTokenFrom},
		"gatewayToken.command":         {"minLength": 1},
		"gatewayToken.ttlMs":           {"minimum": 0, "maximum": maxTTLMs},
		"providerKey.from":             {"enum": providerKeyFrom},
		"providerKey.command":          {"minLength": 1},
		"providerKey.ttlMs":            {"minimum": 0, "maximum": maxTTLMs},
	} {
		fields[k] = v
	}
	types := maps.Clone(ruleTypes)
	for k, v := range map[string]map[string]any{
		"envCredential": {"required": []string{"name", "host", "kind"}},
		"presetUse":     {"required": []string{"name"}},
		"httpServer":    {"required": []string{"type", "url"}, "not": obj{"required": []string{"token", "oauth"}}},
		"stdioServer":   {"required": []string{"type", "command"}},
		"fromEnv":       {"required": []string{"fromEnv"}},
		"oauthServer":   {"dependencies": obj{"clientSecret": []string{"clientId"}}},
		// A host other than these two names its kind, as apply wants.
		"repoConfig": {
			"if":   obj{"required": []string{"host"}, "properties": obj{"host": obj{"not": obj{"enum": []string{github.Kind.Host, gitlab.Kind.Host}}}}},
			"then": obj{"required": []string{"kind"}},
		},
		"repoToken":         {"oneOf": []any{obj{"required": []string{"fromEnv"}}, obj{"required": []string{"from"}}}},
		"anthropicProvider": {"required": []string{"type"}},
		"gatewayProvider":   {"required": []string{"type", "baseUrl", "token"}},
		// A key from a command names it; ttlMs goes with a command's key only.
		"providerKey": {
			"required": []string{"from"},
			"if":       obj{"properties": obj{"from": obj{"const": "command"}}},
			"then":     obj{"required": []string{"command"}},
			"dependencies": obj{
				"command": obj{"properties": obj{"from": obj{"const": "command"}}},
				"ttlMs":   obj{"properties": obj{"from": obj{"enum": []string{"apiKeyHelper", "command"}}}},
			},
		},
		// command and ttlMs go with a token from a command only.
		"gatewayToken": {
			"oneOf": []any{obj{"required": []string{"fromEnv"}}, obj{"required": []string{"from"}}},
			"dependencies": obj{
				"command": obj{"required": []string{"from"}, "properties": obj{"from": obj{"const": "command"}}},
				"ttlMs":   obj{"required": []string{"from"}, "properties": obj{"from": obj{"const": "command"}}},
			},
		},
	} {
		types[k] = v
	}
	m := &schemaMaker{defs: obj{}, omit: map[string]bool{"Rule.sender": true, "Credential.holdSeconds": true, "envCredential.holdSeconds": true}, fields: fields, types: types}
	return document(m, reflect.TypeFor[config](), "clam.json")
}

// presetSchemaOf is the schema of a preset's file, made from preset.
func presetSchemaOf() obj {
	m := &schemaMaker{defs: obj{}, omit: map[string]bool{"Rule.sender": true, "Rule.credential": true}, fields: maps.Clone(ruleFields), types: maps.Clone(ruleTypes)}
	return document(m, reflect.TypeFor[preset](), "a clam preset")
}

func document(m *schemaMaker, t reflect.Type, title string) obj {
	root := m.object(t)
	root["$schema"] = "http://json-schema.org/draft-07/schema#"
	root["title"] = title
	root["definitions"] = m.defs
	return root
}

func marshalSchema(s obj) []byte {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		panic(err)
	}
	return append(b, '\n')
}

// TestSchemaPinned has the schemas in schema/ be the ones the Go types make.
func TestSchemaPinned(t *testing.T) {
	for path, s := range map[string]obj{
		"schema/clam.schema.json":   configSchemaOf(),
		"schema/preset.schema.json": presetSchemaOf(),
	} {
		got := marshalSchema(s)
		if *update {
			if err := os.WriteFile(path, got, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		want, err := os.ReadFile(filepath.FromSlash(path))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s is not what the Go types make; go test ./cmd/clam -run TestSchemaPinned -update", path)
		}
	}
}
