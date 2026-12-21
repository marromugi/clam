package main

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"clam/host/approval"
)

// sections is an effective content, as readEffective makes it, set out for a
// person: a rule on a line, a server or credential by its name, a host by
// itself, and every other value by where it is. Every value in it is in one
// of them, so content that differs reads differently.
func sections(v map[string]any) []approval.Section {
	if v == nil {
		return nil
	}
	var out []approval.Section
	add := func(name string, items ...approval.Item) {
		if len(items) > 0 {
			out = append(out, approval.Section{Name: name, Items: items})
		}
	}
	conf, _ := v["config"].(map[string]any)
	var settings []approval.Item
	for _, key := range slices.Sorted(maps.Keys(conf)) {
		val := conf[key]
		switch key {
		case "rules":
			add("rules", ruleItems(val)...)
		case "presets":
			add("presets", namedItems(val, "name")...)
		case "credentials":
			add("credentials", namedItems(val, "name")...)
		case "privateHosts", "tools":
			add(key, valueItems(val)...)
		case "allow":
			allow, _ := val.(map[string]any)
			for _, k := range slices.Sorted(maps.Keys(allow)) {
				add("allow."+k, valueItems(allow[k])...)
			}
		case "mcpServers":
			servers, _ := val.(map[string]any)
			var items []approval.Item
			for _, name := range slices.Sorted(maps.Keys(servers)) {
				s, _ := servers[name].(map[string]any)
				rest := map[string]any{}
				for k, x := range s {
					switch k {
					case "rules":
						add("rules of MCP server "+name, ruleItems(x)...)
					case "credentials":
						add("credentials of MCP server "+name, namedItems(x, "name")...)
					default:
						rest[k] = x
					}
				}
				items = append(items, approval.Item{Key: name, Fields: flatten("", rest)})
			}
			add("MCP servers", items...)
		default:
			for _, f := range flatten(key, val) {
				settings = append(settings, approval.Item{Key: f.Name, Fields: []approval.Field{{Values: f.Values, List: f.List}}})
			}
		}
	}
	add("settings", settings...)
	ps, _ := v["presets"].(map[string]any)
	for _, name := range slices.Sorted(maps.Keys(ps)) {
		add("rules of preset "+name, ruleItems(ps[name])...)
	}
	files, _ := v["files"].(map[string]any)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		var items []approval.Item
		for _, f := range flatten("", files[name]) {
			items = append(items, approval.Item{Key: f.Name, Fields: []approval.Field{{Values: f.Values, List: f.List}}})
		}
		add("file "+name, items...)
	}
	return out
}

// ruleItems are rules, one item each, keyed by the whole rule, with its place
// in the list: the first rule that fits a request is the one that decides.
func ruleItems(v any) []approval.Item {
	list, _ := v.([]any)
	var out []approval.Item
	seen := map[string]int{}
	for i, x := range list {
		key := ruleLine(x)
		// A rule given again is an item of its own, so each place shows.
		if seen[key]++; seen[key] > 1 {
			key += fmt.Sprintf("  (again, #%d)", seen[key])
		}
		out = append(out, approval.Item{Key: key, Fields: []approval.Field{{Name: "order", Values: []string{strconv.Itoa(i + 1)}}}})
	}
	return out
}

// ruleLine is a rule as one line: its methods, URL, and every other field.
func ruleLine(v any) string {
	r, ok := v.(map[string]any)
	if !ok {
		return scalar(v)
	}
	rest := maps.Clone(r)
	var methods []string
	if ms, ok := r["methods"].([]any); ok {
		for _, m := range ms {
			methods = append(methods, scalar(m))
		}
		if len(methods) == 0 {
			methods = []string{"[]"}
		}
		delete(rest, "methods")
	}
	scheme := "https"
	if s, ok := r["scheme"].(string); ok && (s == "http" || s == "https") {
		scheme = s
		delete(rest, "scheme")
	}
	host, hasHost := r["host"].(string)
	path, hasPath := r["pathPrefix"].(string)
	// Joined, a host that is not a bare name, or a path that does not start
	// with /, would read as another URL.
	if hasHost && !hostLike.MatchString(host) || hasPath && !strings.HasPrefix(path, "/") {
		hasHost = false
	}
	if hasHost && hasPath {
		delete(rest, "host")
		delete(rest, "pathPrefix")
	}
	parts := []string{strings.Join(methods, ",")}
	if hasHost && hasPath {
		parts = append(parts, scalar(scheme+"://"+host+path))
	} else if scheme != "https" {
		parts = append(parts, "scheme="+scalar(scheme))
	}
	for _, f := range flatten("", rest) {
		parts = append(parts, f.String())
	}
	return strings.Join(parts, " ")
}

// namedItems are list's objects, keyed by their field key.
func namedItems(v any, key string) []approval.Item {
	list, _ := v.([]any)
	var out []approval.Item
	for i, x := range list {
		o, ok := x.(map[string]any)
		name, isString := o[key].(string)
		if !ok || !isString {
			out = append(out, approval.Item{Key: fmt.Sprintf("#%d", i), Fields: flatten("", x)})
			continue
		}
		rest := maps.Clone(o)
		delete(rest, key)
		out = append(out, approval.Item{Key: name, Fields: flatten("", rest)})
	}
	return out
}

// valueItems are list's values, each its own item.
func valueItems(v any) []approval.Item {
	list, ok := v.([]any)
	if !ok {
		return []approval.Item{{Key: scalar(v)}}
	}
	var out []approval.Item
	for _, x := range list {
		out = append(out, approval.Item{Key: scalar(x)})
	}
	return out
}

// flatten is v as fields, each named by where it is under prefix: an object's
// values by their keys, a list of plain values as one field, any other list's
// values by their place.
func flatten(prefix string, v any) []approval.Field {
	join := func(k string) string {
		if k = scalar(k); prefix == "" {
			return k
		}
		return prefix + "." + k
	}
	switch v := v.(type) {
	case map[string]any:
		var out []approval.Field
		for _, k := range slices.Sorted(maps.Keys(v)) {
			out = append(out, flatten(join(k), v[k])...)
		}
		if len(out) == 0 && prefix != "" {
			out = append(out, approval.Field{Name: prefix, Values: []string{"{}"}})
		}
		return out
	case []any:
		plain := true
		var values []string
		for _, x := range v {
			switch x.(type) {
			case map[string]any, []any:
				plain = false
			}
			values = append(values, scalar(x))
		}
		if plain {
			return []approval.Field{{Name: prefix, Values: values, List: true}}
		}
		var out []approval.Field
		for i, x := range v {
			out = append(out, flatten(fmt.Sprintf("%s[%d]", prefix, i), x)...)
		}
		return out
	}
	return []approval.Field{{Name: prefix, Values: []string{scalar(v)}}}
}

var (
	bare     = regexp.MustCompile(`^[A-Za-z0-9_./:@*{}-]+$`)
	hostLike = regexp.MustCompile(`^[a-z0-9.*{}-]+$`)
	// notString is what a bare string would be read as another JSON value.
	notString = regexp.MustCompile(`^(null|true|false|\{\}|-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?)$`)
)

// scalar is a plain JSON value as text: a string bare when it reads plainly
// and as no other value, else quoted.
func scalar(v any) string {
	switch v := v.(type) {
	case string:
		if bare.MatchString(v) && !notString.MatchString(v) {
			return v
		}
		b, _ := approval.Marshal(v)
		return string(b)
	case nil:
		return "null"
	case map[string]any, []any:
		b, _ := approval.Marshal(v)
		return string(b)
	}
	return fmt.Sprint(v)
}
