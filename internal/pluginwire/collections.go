package pluginwire

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

const (
	MaxCollections       = 16 // owned or imported, per package
	MaxCollectionExports = 8

	recordReadGrant  = "records.read"
	recordWriteGrant = "records.write"
)

// CollectionDescriptor declares records that this package owns. Each export is
// a selection of the stored fields that another package can bind to.
type CollectionDescriptor struct {
	ID      string     `json:"id"`
	Version int        `json:"version"`
	Fields  []Field    `json:"fields"`
	Exports []Contract `json:"exports,omitempty"`
}

func (c CollectionDescriptor) Contract() Contract {
	return Contract{Version: c.Version, Fields: c.Fields}
}

// CollectionBinding is a local collection name resolved against the applied
// config. It identifies the data without the owner's runtime generation.
type CollectionBinding struct {
	Owner      string `json:"owner"`   // Configured instance.
	Package    string `json:"package"` // Name the owner's package declares.
	Dataset    string `json:"dataset"`
	Collection string `json:"collection"`
	Stored     Contract
	Read       Contract // Same as Stored for the owner, an export for an import.
	Imported   bool
}

// Target names the affected collection in errors and logs.
func (b CollectionBinding) Target() string { return b.Owner + "/" + b.Collection }

func (d Descriptor) Collection(id string) (CollectionDescriptor, bool) {
	i := slices.IndexFunc(d.Collections, func(c CollectionDescriptor) bool { return c.ID == id })
	if i < 0 {
		return CollectionDescriptor{}, false
	}
	return d.Collections[i], true
}

func (d Descriptor) checkCollectionFeature() error {
	required := slices.Contains(d.RequiredFeatures, "collections")
	declared := len(d.Collections) != 0 || len(d.CollectionReads) != 0
	if (required || declared) && d.APIVersion != 2 {
		return errors.New("collections require API 2")
	}
	if declared && !required {
		return errors.New("collections and collection_reads require collections in required_features")
	}
	return nil
}

func (d Descriptor) validateCollections() error {
	if err := d.checkCollectionFeature(); err != nil {
		return err
	}
	if len(d.Collections) > MaxCollections || len(d.CollectionReads) > MaxCollections {
		return fmt.Errorf("a package can declare at most %d collections and %d collection_reads", MaxCollections, MaxCollections)
	}
	names := make(map[string]bool)
	for _, c := range d.Collections {
		switch {
		case !ValidLocalID(c.ID):
			return fmt.Errorf("invalid collection id %q", c.ID)
		case names[c.ID]:
			return fmt.Errorf("duplicate collection %q", c.ID)
		}
		names[c.ID] = true
		if err := c.validate(); err != nil {
			return fmt.Errorf("collection %q: %w", c.ID, err)
		}
	}
	for _, alias := range slices.Sorted(maps.Keys(d.CollectionReads)) {
		switch {
		case !ValidLocalID(alias):
			return fmt.Errorf("invalid collection_reads alias %q", alias)
		case names[alias]:
			return fmt.Errorf("collection_reads alias %q is also a collection of this package", alias)
		}
		if err := d.CollectionReads[alias].Validate(); err != nil {
			return fmt.Errorf("collection_reads[%q]: %w", alias, err)
		}
	}
	return d.validateRecordPermissions(names)
}

func (d Descriptor) validateRecordPermissions(owned map[string]bool) error {
	for _, permission := range d.Permissions {
		grant, name, _ := strings.Cut(permission, ":")
		_, imported := d.CollectionReads[name]
		switch {
		case grant == recordWriteGrant && imported:
			return fmt.Errorf("permission %q: imported collections are read-only", permission)
		case grant == recordWriteGrant && !owned[name], grant == recordReadGrant && !owned[name] && !imported:
			return fmt.Errorf("permission %q names an undeclared collection", permission)
		}
	}
	return nil
}

func (c CollectionDescriptor) validate() error {
	stored := c.Contract()
	if err := stored.Validate(); err != nil {
		return err
	}
	if len(c.Exports) > MaxCollectionExports {
		return fmt.Errorf("exports cannot exceed %d contracts", MaxCollectionExports)
	}
	versions := make(map[int]bool)
	for i, e := range c.Exports {
		if err := e.Validate(); err != nil {
			return fmt.Errorf("exports[%d]: %w", i+1, err)
		}
		if versions[e.Version] {
			return fmt.Errorf("exports: duplicate version %d", e.Version)
		}
		versions[e.Version] = true
		if !stored.includes(e.Fields) {
			return fmt.Errorf("exports[%d]: every field must match a field of the collection", i+1)
		}
	}
	return nil
}

// Export returns nil if the package exports read, or explains the mismatch.
func (c CollectionDescriptor) Export(read Contract) error {
	for _, e := range c.Exports {
		if e.Version != read.Version {
			continue
		}
		if e.Equal(read) {
			return nil
		}
		return fmt.Errorf("contract mismatch with export version %d of collection %q", read.Version, c.ID)
	}
	return fmt.Errorf("collection %q does not export contract version %d", c.ID, read.Version)
}

func (c Contract) includes(fields []Field) bool {
	for _, f := range fields {
		i := slices.IndexFunc(c.Fields, func(g Field) bool { return g.Name == f.Name })
		if i < 0 || !sameFields([]Field{c.Fields[i]}, []Field{f}) {
			return false
		}
	}
	return true
}

// Accepts reports whether data stored under prior is valid under c unchanged.
// A later version can add optional fields. Defaults would make an unchanged
// record read differently, so an added field cannot have one.
func (c Contract) Accepts(prior Contract) bool {
	if c.Equal(prior) {
		return true
	}
	if c.Version <= prior.Version || !c.includes(prior.Fields) {
		return false
	}
	for _, f := range c.Fields {
		added := !slices.ContainsFunc(prior.Fields, func(p Field) bool { return p.Name == f.Name })
		if added && (f.Required || f.Default != nil) {
			return false
		}
	}
	return true
}

// QueryFields lists the top-level scalars that record filters and sorting
// accept. They use the comparison rules of ticket fields.
func (c Contract) QueryFields() TicketFieldCatalog {
	out := make(TicketFieldCatalog)
	for _, f := range c.Fields {
		if f.Type != "string" && f.Type != "int" && f.Type != "bool" {
			continue
		}
		f.Required, f.Default = false, nil
		out[f.Name] = TicketFieldSchema{Field: f, Filterable: true, Sortable: true}
	}
	return out
}
