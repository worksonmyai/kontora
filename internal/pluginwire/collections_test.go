package pluginwire

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func issueCollection() CollectionDescriptor {
	title, status := Field{Name: "title", Type: "string", Required: true}, Field{Name: "status", Type: "string", Enum: []string{"open", "closed"}}
	return CollectionDescriptor{
		ID: "issues", Version: 2, Fields: []Field{title, status, {Name: "rank", Type: "int"}, {Name: "labels", Type: "string_list"}},
		Exports: []Contract{{Version: 1, Fields: []Field{status, title}}},
	}
}

func TestCollectionDeclarations(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		change     func(*Descriptor)
	}{
		{"valid", "", func(*Descriptor) {}},
		{"API 1", "API 2", func(d *Descriptor) { d.APIVersion = 1 }},
		{"no feature", "required_features", func(d *Descriptor) { d.RequiredFeatures = nil }},
		{"duplicate owner", "duplicate collection", func(d *Descriptor) { d.Collections = append(d.Collections, issueCollection()) }},
		{"path in id", "invalid collection id", func(d *Descriptor) { d.Collections[0].ID = "../issues" }},
		{"no version", "version", func(d *Descriptor) { d.Collections[0].Version = 0 }},
		{"no fields", "requires fields", func(d *Descriptor) { d.Collections[0].Fields = nil }},
		{"secret", "sensitive", func(d *Descriptor) {
			d.Collections[0].Fields = append(d.Collections[0].Fields, Field{Name: "token", Type: "string", Sensitive: true})
		}},
		{"unknown export", "must match a field", func(d *Descriptor) { d.Collections[0].Exports[0].Fields[0].Name = "state" }},
		{"wider export", "must match a field", func(d *Descriptor) { d.Collections[0].Exports[0].Fields[0].Enum = nil }},
		{"duplicate export", "duplicate version", func(d *Descriptor) {
			d.Collections[0].Exports = append(d.Collections[0].Exports, d.Collections[0].Exports[0])
		}},
		{"alias collides", "also a collection", func(d *Descriptor) { d.CollectionReads["issues"] = d.CollectionReads["builds"] }},
		{"bad alias", "invalid collection_reads alias", func(d *Descriptor) { d.CollectionReads["ci/builds"] = d.CollectionReads["builds"] }},
		{"empty import", "requires fields", func(d *Descriptor) { d.CollectionReads["builds"] = Contract{Version: 1} }},
		{"undeclared read", "undeclared collection", func(d *Descriptor) { d.Permissions = []string{"records.read:other"} }},
		{"undeclared write", "undeclared collection", func(d *Descriptor) { d.Permissions = []string{"records.write:other"} }},
		{"write to import", "read-only", func(d *Descriptor) { d.Permissions = []string{"records.write:builds"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := Descriptor{
				APIVersion: 2, RequiredFeatures: []string{"collections"}, Collections: []CollectionDescriptor{issueCollection()},
				CollectionReads: map[string]Contract{"builds": {Version: 1, Fields: []Field{{Name: "sha", Type: "string"}}}},
				Permissions:     []string{"records.read:issues", "records.write:issues", "records.read:builds"},
			}
			tc.change(&d)
			err := d.ValidateFieldSchemas()
			if tc.want == "" {
				require.NoError(t, err)
				require.NoError(t, d.ValidateRequirements())
				return
			}
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestContractAccepts(t *testing.T) {
	prior := issueCollection().Contract()
	for _, tc := range []struct {
		name   string
		want   bool
		change func(*Contract)
	}{
		{"same", true, func(*Contract) {}},
		{"documentation and order", true, func(c *Contract) {
			c.Fields[0].Doc = "Issue title"
			c.Fields[0], c.Fields[1] = c.Fields[1], c.Fields[0]
		}},
		{"new optional field", true, func(c *Contract) { c.Version++; c.Fields = append(c.Fields, Field{Name: "url", Type: "string"}) }},
		{"new field without a version", false, func(c *Contract) { c.Fields = append(c.Fields, Field{Name: "url", Type: "string"}) }},
		{"new required field", false, func(c *Contract) {
			c.Version++
			c.Fields = append(c.Fields, Field{Name: "url", Type: "string", Required: true})
		}},
		{"new default", false, func(c *Contract) {
			c.Version++
			c.Fields = append(c.Fields, Field{Name: "url", Type: "string", Default: "none"})
		}},
		{"changed field", false, func(c *Contract) { c.Version++; c.Fields[2].Type = "string" }},
		{"removed field", false, func(c *Contract) { c.Version++; c.Fields = c.Fields[1:] }},
		{"older version", false, func(c *Contract) { c.Version-- }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next := issueCollection().Contract()
			tc.change(&next)
			require.Equal(t, tc.want, next.Accepts(prior))
		})
	}
}

func TestCollectionExport(t *testing.T) {
	c := issueCollection()
	read := issueCollection().Exports[0]
	require.NoError(t, c.Export(read))
	read.Fields = read.Fields[:1]
	require.ErrorContains(t, c.Export(read), "contract mismatch")
	read.Version = 9
	require.ErrorContains(t, c.Export(read), "does not export")
	// The stored contract is private until the owner exports it.
	require.ErrorContains(t, c.Export(c.Contract()), "does not export")
}

func TestRecordRequests(t *testing.T) {
	grants := map[string]bool{"records.read:issues": true, "records.write:issues": true, "tickets.read": true}
	noTickets := map[string]bool{"records.read:issues": true, "records.write:issues": true, "tickets.write": true}
	long := strings.Repeat("x", MaxRecordIDBytes+1)
	for _, tc := range []struct {
		name, op, input, want string
		allowed               map[string]bool
	}{
		{"opaque id", "records.get", `{"collection":"issues","id":"org/repo#42 ../é"}`, "", grants},
		{"empty id", "records.get", `{"collection":"issues","id":""}`, "record id", grants},
		{"long id", "records.get", `{"collection":"issues","id":"` + long + `"}`, "record id", grants},
		{"control character", "records.get", `{"collection":"issues","id":"a\nb"}`, "record id", grants},
		{"qualified collection", "records.get", `{"collection":"tracker/issues","id":"a"}`, "local collection", grants},
		{"other collection", "records.get", `{"collection":"builds","id":"a"}`, "denied", grants},
		{"unrelated grants", "records.get", `{"collection":"issues","id":"a"}`, "denied", map[string]bool{"state.read": true, "tickets.read": true, "records.write:issues": true}},
		{"query", "records.query", `{"collection":"issues","filters":[{"key":"status","equals":"open"}],"sort":{"key":"rank","desc":true},"ticket":"kon-1","limit":100}`, "", grants},
		{"query by ticket", "records.query", `{"collection":"issues","ticket":"kon-1"}`, "denied", noTickets},
		{"large page", "records.query", `{"collection":"issues","limit":101}`, "limit", grants},
		{"create", "records.put", `{"collection":"issues","id":"a","request_id":"r","create":true,"data":{},"link":[{"id":"kon-1","source":"primary","revision":"v"}]}`, "", grants},
		{"update", "records.put", `{"collection":"issues","id":"a","request_id":"r","revision":"v","data":{}}`, "", noTickets},
		{"no intent", "records.put", `{"collection":"issues","id":"a","request_id":"r","data":{}}`, "create = true or", grants},
		{"both intents", "records.put", `{"collection":"issues","id":"a","request_id":"r","create":true,"revision":"v","data":{}}`, "create = true or", grants},
		{"no data", "records.put", `{"collection":"issues","id":"a","request_id":"r","create":true}`, "data", grants},
		{"list data", "records.put", `{"collection":"issues","id":"a","request_id":"r","create":true,"data":[]}`, "data must be an object", grants},
		{"large data", "records.put", `{"collection":"issues","id":"a","request_id":"r","create":true,"data":{"title":"` + strings.Repeat("x", MaxResultDataBytes) + `"}}`, "32 KiB", grants},
		{"ticket link", "records.put", `{"collection":"issues","id":"a","request_id":"r","create":true,"data":{},"link":[{"id":"kon-1","source":"primary","revision":"v"}]}`, "denied", noTickets},
		{"unlink", "records.put", `{"collection":"issues","id":"a","request_id":"r","revision":"v","data":{},"unlink":[{"id":"kon-1","generation":"g"}]}`, "denied", noTickets},
		{"secondary ticket", "records.put", `{"collection":"issues","id":"a","request_id":"r","create":true,"data":{},"link":[{"id":"kon-1","source":"team","revision":"v"}]}`, "primary source", grants},
		{"uninspected ticket", "records.put", `{"collection":"issues","id":"a","request_id":"r","create":true,"data":{},"link":[{"id":"kon-1","source":"primary","revision":" "}]}`, "inspected revisions", grants},
		{"delete", "records.delete", `{"collection":"issues","id":"a","request_id":"r","revision":"v"}`, "", grants},
		{"blind delete", "records.delete", `{"collection":"issues","id":"a","request_id":"r","revision":""}`, "revision is required", grants},
		{"delete read grant", "records.delete", `{"collection":"issues","id":"a","request_id":"r","revision":"v"}`, "denied", map[string]bool{"records.read:issues": true}},
		{"unknown option", "records.delete", `{"collection":"issues","id":"a","request_id":"r","revision":"v","force":true}`, "unknown field", grants},
	} {
		t.Run(tc.name, func(t *testing.T) {
			def, ok := LookupResource(tc.op)
			require.True(t, ok)
			err := def.ValidateReadOptions(json.RawMessage(tc.input), tc.allowed)
			if tc.want == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.want)
			}
		})
	}
	// Ticket writes decode a ticket target. Record writes must not reach them.
	_, err := DecodeResourceWrite("records.put", json.RawMessage(`{}`))
	require.ErrorContains(t, err, "unknown resource write")
}
