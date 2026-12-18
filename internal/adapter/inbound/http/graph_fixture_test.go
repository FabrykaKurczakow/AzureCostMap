package http

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// graphFixtureDir is the captured /api/graph + /api/tree set the SPA tests consume;
// it is data only, written by the Go side.
const graphFixtureDir = "../../../../web/src/test/fixtures/graph"

// TestGraphFixtures_MatchWireShapeAndConserve pins the captured fixtures to the wire
// structs: each file decodes with DisallowUnknownFields, re-encodes to the same key
// set, every graphJSON field appears somewhere in the set, and every container focus
// conserves (Σ non-stub nodes + rest = focus ±0.01).
func TestGraphFixtures_MatchWireShapeAndConserve(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob(filepath.Join(graphFixtureDir, "graph-*.json"))
	if err != nil || len(files) < 5 {
		t.Fatalf("graph fixtures = %v (err %v), want at least 5", files, err)
	}
	seen := map[string]bool{}
	for _, f := range files {
		raw := readFixture(t, f)
		var g graphJSON
		reencoded := roundTrip(t, f, raw, &g)
		for p := range keyPaths(t, raw) {
			seen[p] = true
		}
		if got, want := keyPaths(t, reencoded), keyPaths(t, raw); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: key set changed on round trip:\n got %v\nwant %v", f, sortedKeys(got), sortedKeys(want))
		}
		checkEdgeProps(t, f, raw)
		if g.Focus.Kind == "resource" {
			if g.Rest != nil {
				t.Errorf("%s: resource focus has rest", f)
			}
			checkRootReach(t, f, g)
			continue
		}
		sum := 0.0
		for _, n := range g.Nodes {
			if !n.Stub {
				sum += n.Amount
			}
		}
		if g.Rest != nil {
			sum += g.Rest.Amount
		}
		if math.Abs(sum-g.Focus.Amount) > 0.01 {
			t.Errorf("%s: Σ children + rest = %.4f, focus = %.4f", f, sum, g.Focus.Amount)
		}
	}
	for p := range structPaths(reflect.TypeOf(graphJSON{}), "") {
		if !seen[p] {
			t.Errorf("wire field %s is absent from every graph fixture", p)
		}
	}

	tree := readFixture(t, filepath.Join(graphFixtureDir, "tree.json"))
	var tj treeRootJSON
	if got, want := keyPaths(t, roundTrip(t, "tree.json", tree, &tj)), keyPaths(t, tree); !reflect.DeepEqual(got, want) {
		t.Errorf("tree.json: key set changed on round trip")
	}
}

// edgePropKeys pins each edge type's props keys; every other type carries {}.
var edgePropKeys = map[string][]string{"attaches_disk": {"caching", "lun"}, "in_lb_pool": {"pool"}}

// checkEdgeProps asserts each edge's props hold exactly the keys of its type.
func checkEdgeProps(t *testing.T, name string, raw []byte) {
	t.Helper()
	var doc struct {
		Edges []struct {
			Type  string         `json:"type"`
			Props map[string]any `json:"props"`
		} `json:"edges"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	for _, e := range doc.Edges {
		got := make([]string, 0, len(e.Props))
		for k := range e.Props {
			got = append(got, k)
		}
		sort.Strings(got)
		want := edgePropKeys[e.Type]
		if want == nil {
			want = []string{}
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %s props keys %v, want %v", name, e.Type, got, want)
		}
	}
}

// checkRootReach asserts a root focus's figures: with - own = Σ by_type, and Σ listed
// reach + attachments.rest = the whole reach = the exclusive part (with - own) + the
// shared nodes at full EUR, ±0.01.
func checkRootReach(t *testing.T, name string, g graphJSON) {
	t.Helper()
	a := g.Focus.Attachments
	if a == nil {
		return
	}
	byType := 0.0
	for _, v := range a.ByType {
		byType += v
	}
	if math.Abs(a.WithAttachmentsAmount-a.OwnAmount-byType) > 0.01 {
		t.Errorf("%s: with - own %.4f != Σ by_type %.4f", name, a.WithAttachmentsAmount-a.OwnAmount, byType)
	}
	listed := 0.0
	for _, n := range g.Nodes {
		if n.Kind == "resource" {
			listed += n.Amount
		}
	}
	if a.Rest != nil {
		listed += a.Rest.Amount
	}
	whole := a.WithAttachmentsAmount - a.OwnAmount
	for _, s := range a.Shared {
		whole += s.Amount
	}
	if math.Abs(listed-whole) > 0.01 {
		t.Errorf("%s: Σ listed reach + rest %.4f != exclusive + shared %.4f", name, listed, whole)
	}
}

func readFixture(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	return raw
}

// roundTrip decodes raw into v rejecting unknown fields and returns v re-encoded.
func roundTrip(t *testing.T, name string, raw []byte, v any) []byte {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		t.Fatalf("%s: decoding into the wire type: %v", name, err)
	}
	out, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("%s: re-encoding: %v", name, err)
	}
	return out
}

// keyPaths returns every object key path in a JSON document ("[]" for array items).
func keyPaths(t *testing.T, raw []byte) map[string]bool {
	t.Helper()
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decoding json: %v", err)
	}
	out := map[string]bool{}
	var walk func(v any, prefix string)
	walk = func(v any, prefix string) {
		switch x := v.(type) {
		case map[string]any:
			for k, c := range x {
				out[prefix+"."+k] = true
				walk(c, prefix+"."+k)
			}
		case []any:
			for _, c := range x {
				walk(c, prefix+"[]")
			}
		}
	}
	walk(doc, "")
	return out
}

// structPaths returns the JSON key paths a wire struct type can emit.
func structPaths(typ reflect.Type, prefix string) map[string]bool {
	out := map[string]bool{}
	for typ.Kind() == reflect.Pointer || typ.Kind() == reflect.Slice {
		if typ.Kind() == reflect.Slice {
			prefix += "[]"
		}
		typ = typ.Elem()
	}
	if typ.Kind() != reflect.Struct {
		return out
	}
	for i := range typ.NumField() {
		f := typ.Field(i)
		if f.Anonymous { // embedded struct: its fields are promoted to this level
			for p := range structPaths(f.Type, prefix) {
				out[p] = true
			}
			continue
		}
		name := strings.Split(f.Tag.Get("json"), ",")[0]
		out[prefix+"."+name] = true
		for p := range structPaths(f.Type, prefix+"."+name) {
			out[p] = true
		}
	}
	return out
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
