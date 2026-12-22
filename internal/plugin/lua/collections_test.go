package lua

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func TestAPI2Collections(t *testing.T) {
	const prefix = `return require('kontora').plugin{name='tracker',api_version=2,required_features={'collections'},`
	_, desc, err := loadAPI2(t, prefix+`permissions={'records.write:issues','records.read:builds'},
  collections={{id='issues',version=2,fields={{name='title',type='string',required=true},{name='rank',type='int'}},
    exports={{version=1,fields={{name='title',type='string',required=true}}}}}},
  collection_reads={builds={version=3,fields={{name='sha',type='string'}}}}}`)
	require.NoError(t, err)
	title := pluginwire.Field{Name: "title", Type: "string", Required: true}
	require.Equal(t, []pluginwire.CollectionDescriptor{{
		ID: "issues", Version: 2, Fields: []pluginwire.Field{title, {Name: "rank", Type: "int"}},
		Exports: []pluginwire.Contract{{Version: 1, Fields: []pluginwire.Field{title}}},
	}}, desc.Collections)
	require.Equal(t, map[string]pluginwire.Contract{"builds": {Version: 3, Fields: []pluginwire.Field{{Name: "sha", Type: "string"}}}}, desc.CollectionReads)

	for _, tc := range []struct{ declaration, want string }{
		{`collections={{id='issues',fields={{name='a',type='int'}}}}`, "version is required"},
		{`collections={{id=1,version=1,fields={{name='a',type='int'}}}}`, "id must be a string"},
		{`collections={{id='issues',version=1,fields={{name='a',type='int'}},dataset='work'}}`, `unknown key "dataset"`},
		{`collections={issues={version=1,fields={{name='a',type='int'}}}}`, "collections"},
		{`collections={{id='issues',version=1,fields={{name='a',type='int'}},exports={{version=1,id='x',fields={}}}}}`, `exports[1]: unknown key "id"`},
		{`collection_reads={{version=1,fields={{name='a',type='int'}}}}`, "collection_reads must map"},
		{`permissions={'records.read:issues'}`, "undeclared collection"},
	} {
		_, _, err := loadAPI2(t, prefix+tc.declaration+`}`)
		require.ErrorIs(t, err, ErrInvalidDescriptor, tc.declaration)
		require.ErrorContains(t, err, tc.want, tc.declaration)
	}
}
