package configload

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestProductionConfigLoadsUseConfigload(t *testing.T) {
	const configImport = `"github.com/worksonmyai/kontora/internal/config"`
	const loaderDir = "../../internal/configload"
	files := token.NewFileSet()
	err := filepath.WalkDir("../..", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if path == loaderDir || name == "vendor" || name == "testdata" || name == "node_modules" || (path != "../.." && strings.HasPrefix(name, ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(files, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		for _, imp := range file.Imports {
			if imp.Path.Value != configImport {
				continue
			}
			alias := "config"
			if imp.Name != nil {
				alias = imp.Name.Name
			}
			if alias == "." {
				t.Errorf("%s: dot import prevents checking for direct config loads", path)
				continue
			}
			ast.Inspect(file, func(node ast.Node) bool {
				sel, ok := node.(*ast.SelectorExpr)
				if !ok || (sel.Sel.Name != "Load" && sel.Sel.Name != "LoadReader" && sel.Sel.Name != "ReadDaemonConnection") {
					return true
				}
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == alias {
					t.Errorf("%s: use configload instead of %s.%s", files.Position(sel.Pos()), alias, sel.Sel.Name)
				}
				return true
			})
		}
		return nil
	})
	require.NoError(t, err)
}
