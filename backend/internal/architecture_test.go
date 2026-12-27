package internal

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	module = "appleseum/backend/internal/"
)

// dependencies lists, for every package, the packages of this module it may
// import. A package missing here fails the test, so a new one declares its place.
var dependencies = map[string][]string{
	"fault":        nil,
	"product":      nil,
	"httpclient":   {"product"},
	"rawlog":       {"product", "httpclient"},
	"artwork":      nil,
	"netcompat":    {"rawlog"},
	"ishlauncher":  {"netcompat", "httpclient"},
	"distribution": nil,
	"fsutil":       nil,
	"searchnorm":   nil,
	"storeindex":   {"artwork"},
	"wire":         {"fault", "storeindex"},
	"vault":        {"fault", "wire"},
	"paging":       {"fault", "wire"},
	"db":           {"fault", "wire", "vault", "paging", "artwork", "searchnorm", "rawlog"},
	"debuglog":     {"fault", "wire", "paging", "rawlog", "product"},
	"account":      {"fault", "wire", "vault", "db"},
	"library":      {"fault", "wire", "db", "artwork", "rawlog"},
	"hosting":      {"fault", "wire", "db"},
	"catalog":      {"fault", "wire", "paging", "db", "account", "library"},
	"session":      {"fault", "wire", "vault", "db", "account", "library", "catalog", "hosting", "rawlog"},
	"storeadmin":   {"fault", "wire", "vault", "db", "account", "storeindex", "rawlog", "fsutil", "httpclient"},
	"storeclient":  {"fault", "wire", "paging", "db", "library", "searchnorm", "storeindex", "rawlog", "fsutil", "httpclient"},
	"updatecheck":  {"wire", "product", "rawlog", "httpclient"},
	"api":          {"fault", "wire", "vault", "paging", "db", "account", "library", "hosting", "session", "debuglog", "artwork", "rawlog", "storeadmin", "storeclient", "updatecheck"},
	"app":          {"api", "session", "library", "db", "account", "debuglog", "product", "rawlog", "storeadmin", "storeclient", "updatecheck"},
}

// Only these packages may use the database or serve HTTP.
var (
	sqlUsers  = []string{"db"}
	httpUsers = []string{"api", "app", "debuglog", "rawlog", "session", "account", "storeadmin", "storeclient", "updatecheck", "ishlauncher", "httpclient"}
)

var (
	sqlStatement = regexp.MustCompile(`(?i)^\s*(SELECT|INSERT|UPDATE|CREATE|DROP|PRAGMA)\s|^\s*DELETE\s+FROM\s`)
	sqlFragment  = regexp.MustCompile(`(?i)\b(SELECT|INSERT|UPDATE|DELETE|WHERE|FROM|PRAGMA)\b`)
)

func TestLayerBoundaries(t *testing.T) {
	err := filepath.WalkDir(".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		pkg := strings.Split(filepath.ToSlash(path), "/")[0]
		allowed, known := dependencies[pkg]
		if !known {
			t.Errorf("%s: package %s has no entry in dependencies", path, pkg)
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		for _, spec := range file.Imports {
			dependency, _ := strconv.Unquote(spec.Path.Value)
			if inner, ok := strings.CutPrefix(dependency, module); ok && !slices.Contains(allowed, strings.Split(inner, "/")[0]) {
				t.Errorf("%s: %s may not import %s", path, pkg, inner)
			}
			if dependency == "database/sql" && !slices.Contains(sqlUsers, pkg) {
				t.Errorf("%s: only db uses the database", path)
			}
			if dependency == "net/http" && !slices.Contains(httpUsers, pkg) {
				t.Errorf("%s: %s must not depend on HTTP", path, pkg)
			}
		}
		if pkg != "httpclient" {
			checkHttpClientUsage(t, path, file)
		}
		if pkg != "db" {
			ast.Inspect(file, func(node ast.Node) bool {
				if literal, ok := node.(*ast.BasicLit); ok && literal.Kind == token.STRING {
					if value, _ := strconv.Unquote(literal.Value); sqlStatement.MatchString(value) {
						t.Errorf("%s: SQL belongs in store", path)
					}
				}
				return true
			})
		} else {
			checkSqlParameterization(t, path, file)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func checkHttpClientUsage(t *testing.T, path string, file *ast.File) {
	t.Helper()
	ast.Inspect(file, func(node ast.Node) bool {
		switch expr := node.(type) {
		case *ast.CompositeLit:
			if sel, ok := expr.Type.(*ast.SelectorExpr); ok {
				if ident, ok := sel.X.(*ast.Ident); ok && ident.Name == "http" && sel.Sel.Name == "Client" {
					t.Errorf("%s: outgoing HTTP clients must use httpclient.New", path)
				}
			}
		case *ast.CallExpr:
			if fn, ok := expr.Fun.(*ast.Ident); ok && fn.Name == "new" && len(expr.Args) == 1 {
				if sel, ok := expr.Args[0].(*ast.SelectorExpr); ok {
					if ident, ok := sel.X.(*ast.Ident); ok && ident.Name == "http" && sel.Sel.Name == "Client" {
						t.Errorf("%s: outgoing HTTP clients must use httpclient.New", path)
					}
				}
			}
		case *ast.SelectorExpr:
			if ident, ok := expr.X.(*ast.Ident); ok && ident.Name == "http" {
				switch expr.Sel.Name {
				case "DefaultClient", "DefaultTransport", "Get", "Head", "Post", "PostForm":
					t.Errorf("%s: outgoing HTTP clients must use httpclient.New", path)
				}
			}
		}
		return true
	})
}

func checkSqlParameterization(t *testing.T, path string, file *ast.File) {
	t.Helper()
	ast.Inspect(file, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.BinaryExpr:
			if n.Op != token.ADD {
				return true
			}
			checkQuoteBoundary(t, path, n.X, true)
			checkQuoteBoundary(t, path, n.Y, false)
		case *ast.AssignStmt:
			if n.Tok != token.ADD_ASSIGN {
				return true
			}
			for _, rhs := range n.Rhs {
				if lit, ok := rhs.(*ast.BasicLit); ok && lit.Kind == token.STRING {
					if val, err := strconv.Unquote(lit.Value); err == nil && strings.Count(val, "'")%2 != 0 {
						t.Errorf("%s: SQL string += has unbalanced single quote; use a ? parameter", path)
					}
				}
			}
		case *ast.CallExpr:
			if name, ok := fmtSprintCall(n); ok {
				for _, arg := range n.Args {
					if lit, ok := arg.(*ast.BasicLit); ok && lit.Kind == token.STRING {
						if val, err := strconv.Unquote(lit.Value); err == nil && sqlFragment.MatchString(val) {
							t.Errorf("%s: SQL query must not use fmt.%s; use ? parameters", path, name)
						}
					}
				}
			}
			idx := sqlQueryArgIndex(n.Fun)
			if idx < 0 || idx >= len(n.Args) {
				return true
			}
			ast.Inspect(n.Args[idx], func(inner ast.Node) bool {
				if call, ok := inner.(*ast.CallExpr); ok {
					if name, ok := fmtSprintCall(call); ok {
						t.Errorf("%s: SQL query must not use fmt.%s; use ? parameters", path, name)
					}
				}
				return true
			})
		}
		return true
	})
}

func checkQuoteBoundary(t *testing.T, path string, expr ast.Expr, suffix bool) {
	t.Helper()
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return
	}
	val, err := strconv.Unquote(lit.Value)
	if err != nil {
		return
	}
	if suffix && strings.HasSuffix(val, "'") {
		t.Errorf("%s: SQL string concatenation ends with single quote; use a ? parameter", path)
	}
	if !suffix && strings.HasPrefix(val, "'") {
		t.Errorf("%s: SQL string concatenation starts with single quote; use a ? parameter", path)
	}
}

func fmtSprintCall(call *ast.CallExpr) (string, bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return "", false
	}
	ident, ok := sel.X.(*ast.Ident)
	if !ok || ident.Name != "fmt" {
		return "", false
	}
	switch sel.Sel.Name {
	case "Sprintf", "Sprint", "Sprintln":
		return sel.Sel.Name, true
	}
	return "", false
}

func sqlQueryArgIndex(fun ast.Expr) int {
	for {
		switch e := fun.(type) {
		case *ast.IndexExpr:
			fun = e.X
		case *ast.IndexListExpr:
			fun = e.X
		default:
			switch f := fun.(type) {
			case *ast.SelectorExpr:
				switch f.Sel.Name {
				case "Query", "QueryRow", "Exec", "Prepare":
					return 0
				case "QueryContext", "QueryRowContext", "ExecContext", "PrepareContext":
					return 1
				}
			case *ast.Ident:
				switch f.Name {
				case "exists", "changed":
					return 2
				case "collect":
					return 3
				}
			}
			return -1
		}
	}
}
