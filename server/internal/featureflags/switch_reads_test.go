package featureflags

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var sqlSettingRead = regexp.MustCompile(`(?i)\bsettings\s*->>?\s*'([^']+)'`)

func recordSQLSwitchReads(reads map[string]string, body, name string, firstLine int) {
	for _, match := range sqlSettingRead.FindAllStringSubmatchIndex(body, -1) {
		pos := token.Position{Filename: name, Line: firstLine + strings.Count(body[:match[0]], "\n")}
		reads[body[match[2]:match[3]]] = pos.String()
	}
}

func switchReads(source fs.FS) (map[string]string, error) {
	reads := make(map[string]string)
	files := make(map[string]*ast.File)
	fileSet := token.NewFileSet()
	err := fs.WalkDir(source, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		switch {
		case strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") && !strings.Contains(name, "/generated/"):
			body, err := fs.ReadFile(source, name)
			if err != nil {
				return err
			}
			file, err := parser.ParseFile(fileSet, name, body, 0)
			if err != nil {
				return err
			}
			files[name] = file
		case strings.HasPrefix(name, "pkg/db/queries/") && strings.HasSuffix(name, ".sql"):
			body, err := fs.ReadFile(source, name)
			if err != nil {
				return err
			}
			recordSQLSwitchReads(reads, string(body), name, 1)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	constants := make(map[string][]*ast.Object)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		file := files[name]
		for key, object := range file.Scope.Objects {
			if object.Kind == ast.Con {
				index := path.Join(path.Dir(name), key)
				constants[index] = append(constants[index], object)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		file := files[name]
		imports := make(map[string]string)
		for _, spec := range file.Imports {
			target, _ := strconv.Unquote(spec.Path.Value)
			alias := path.Base(target)
			if spec.Name != nil {
				alias = spec.Name.Name
			}
			imports[alias] = target
		}
		ast.Inspect(file, func(node ast.Node) bool {
			var expression ast.Expr
			switch value := node.(type) {
			case *ast.BasicLit:
				if value.Kind == token.STRING && strings.HasPrefix(value.Value, "`") {
					pos := fileSet.Position(value.Pos())
					recordSQLSwitchReads(reads, value.Value, name, pos.Line)
				}
			case *ast.CallExpr:
				if i := switchReadArg(value.Fun, imports); i >= 0 && i < len(value.Args) {
					expression = value.Args[i]
				}
			case *ast.IndexExpr:
				if identifier, ok := value.X.(*ast.Ident); ok && identifier.Name == "settings" {
					expression = value.Index
				}
			}
			if expression != nil {
				for _, key := range switchReadStrings(expression, path.Dir(name), imports, constants, 0) {
					reads[key] = fileSet.Position(expression.Pos()).String()
				}
			}
			return true
		})
	}
	return reads, nil
}

func switchReadArg(fn ast.Expr, imports map[string]string) int {
	switch value := fn.(type) {
	case *ast.Ident:
		switch value.Name {
		case "runDiskMode", "envBool", "boolFromEnv", "durationFromEnv", "bytesFromEnv", "intFromEnv", "shellArgsFromEnv", "appURLFromEnv", "patternsFromEnv":
			return 0
		case "resolveDaemonDisableSignal", "resolveDaemonDurationOverride":
			return 1
		}
	case *ast.SelectorExpr:
		pkg, _ := value.X.(*ast.Ident)
		if pkg != nil && imports[pkg.Name] == "os" && (value.Sel.Name == "Getenv" || value.Sel.Name == "LookupEnv") {
			return 0
		}
		if value.Sel.Name == "IsEnabled" || value.Sel.Name == "Decision" || value.Sel.Name == "Variant" {
			return 1
		}
	}
	return -1
}

// Source inspection includes every build variant of a package constant.
func switchReadStrings(expr ast.Expr, dir string, imports map[string]string, constants map[string][]*ast.Object, depth int) []string {
	if depth > 20 {
		return nil
	}
	var objects []*ast.Object
	switch value := expr.(type) {
	case *ast.BasicLit:
		if key, err := strconv.Unquote(value.Value); err == nil && key != "" {
			return []string{key}
		}
	case *ast.Ident:
		if value.Obj != nil {
			objects = []*ast.Object{value.Obj}
		} else {
			objects = constants[path.Join(dir, value.Name)]
		}
	case *ast.SelectorExpr:
		pkg, ok := value.X.(*ast.Ident)
		if !ok {
			return nil
		}
		target, local := strings.CutPrefix(imports[pkg.Name], "github.com/multica-ai/multica/server/")
		if !local {
			return nil
		}
		dir = target
		objects = constants[path.Join(dir, value.Sel.Name)]
	}
	var keys []string
	for _, object := range objects {
		if object.Kind != ast.Con {
			continue
		}
		spec := object.Decl.(*ast.ValueSpec)
		for i, name := range spec.Names {
			if name.Name == object.Name && i < len(spec.Values) {
				keys = append(keys, switchReadStrings(spec.Values[i], dir, imports, constants, depth+1)...)
			}
		}
	}
	return keys
}
