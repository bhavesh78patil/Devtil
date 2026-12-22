package codegraph

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"path"
	"regexp"
	"sort"
	"strings"
)

const (
	// maxFileBytes leaves out bundles, fixtures and generated blobs that
	// would cost more than they say.
	maxFileBytes = 1 << 20
	maxSymbols   = 600
	maxRepos     = 60
	maxSignature = 160
)

// Symbol is something a file defines.
type Symbol struct {
	Name     string `json:"n"`
	Kind     string `json:"k"`
	Line     int    `json:"l"`
	End      int    `json:"e,omitempty"`
	In       string `json:"c,omitempty"` // the type or class it belongs to
	Sig      string `json:"s,omitempty"`
	Exported bool   `json:"x,omitempty"`
}

// Extract is everything kept about one version of one file.
type Extract struct {
	Lang    string   `json:"g"`
	Lines   int      `json:"n,omitempty"`
	Pkg     string   `json:"p,omitempty"` // package/namespace, or a manifest's module name
	Symbols []Symbol `json:"s,omitempty"`
	Imports []string `json:"i,omitempty"`
}

// skipDirs hold other people's code or build output, even when committed.
var skipDirs = map[string]bool{
	"node_modules": true, "vendor": true, "third_party": true, "bower_components": true,
	"dist": true, "venv": true, "__pycache__": true, "Pods": true, "target": true,
}

var langByExt = map[string]string{
	".go": "go", ".js": "js", ".jsx": "js", ".mjs": "js", ".cjs": "js",
	".ts": "ts", ".tsx": "ts", ".mts": "ts", ".cts": "ts", ".vue": "ts", ".svelte": "ts",
	".py": "python", ".java": "java", ".kt": "kotlin", ".kts": "kotlin", ".scala": "scala",
	".cs": "csharp", ".rs": "rust", ".rb": "ruby", ".php": "php", ".swift": "swift", ".dart": "dart",
	".c": "c", ".h": "c", ".cc": "c", ".cpp": "c", ".cxx": "c", ".hpp": "c",
	".proto": "proto", ".sql": "sql",
}

// manifests mark the root of a module.
var manifests = map[string]string{
	"go.mod": "go", "package.json": "npm", "pom.xml": "maven", "build.gradle": "gradle",
	"build.gradle.kts": "gradle", "pyproject.toml": "python", "setup.py": "python",
	"requirements.txt": "python", "Cargo.toml": "cargo", "composer.json": "composer",
	"Gemfile": "bundler", "pubspec.yaml": "dart", "Package.swift": "swiftpm",
}

func manifestKind(p string) string {
	if k := manifests[path.Base(p)]; k != "" {
		return k
	}
	if strings.HasSuffix(p, ".csproj") {
		return "dotnet"
	}
	return ""
}

// classify says how a path is read, or "" to leave it out.
func classify(p string) string {
	parts := strings.Split(p, "/")
	for _, d := range parts[:len(parts)-1] {
		if skipDirs[d] {
			return ""
		}
	}
	base := parts[len(parts)-1]
	if k := manifestKind(p); k != "" {
		return "manifest:" + k
	}
	if strings.EqualFold(base, "README.md") {
		return "readme"
	}
	low := strings.ToLower(base)
	for _, s := range []string{".min.js", ".pb.go", ".g.dart", ".d.ts", ".designer.cs", ".bundle.js", "_pb2.py"} {
		if strings.HasSuffix(low, s) {
			return ""
		}
	}
	return langByExt[strings.ToLower(path.Ext(base))]
}

// IsTest reports whether a path is a test by the usual conventions.
func IsTest(p string) bool {
	low, base := strings.ToLower("/"+p), path.Base(p)
	for _, d := range []string{"/test/", "/tests/", "/__tests__/", "/spec/", "/testdata/", "/e2e/"} {
		if strings.Contains(low, d) {
			return true
		}
	}
	stem := strings.TrimSuffix(base, path.Ext(base))
	return strings.HasSuffix(stem, "_test") || strings.HasPrefix(stem, "test_") ||
		strings.HasSuffix(stem, ".test") || strings.HasSuffix(stem, ".spec") || strings.HasSuffix(stem, "_spec") ||
		strings.HasSuffix(stem, "Test") || strings.HasSuffix(stem, "Tests") || strings.HasSuffix(stem, "IT")
}

// extract reads one file. It never fails: what cannot be understood is simply
// not in the graph.
func extract(kind string, src []byte) *Extract {
	if m, ok := strings.CutPrefix(kind, "manifest:"); ok {
		return &Extract{Lang: kind, Pkg: manifestName(m, string(src))}
	}
	if kind == "readme" {
		return &Extract{Lang: kind, Pkg: readmeLead(string(src))}
	}
	e := &Extract{Lang: kind, Lines: strings.Count(string(src), "\n") + 1}
	head := src
	if len(head) > 4096 {
		head = head[:4096]
	}
	if strings.IndexByte(string(head), 0) >= 0 {
		return e // binary with a source extension
	}
	switch kind {
	case "go":
		extractGo(e, src)
	case "python", "ruby":
		extractIndented(e, string(src))
	case "sql":
		extractSQL(e, string(src))
	default:
		extractBraces(e, string(src))
	}
	if len(e.Symbols) > maxSymbols {
		e.Symbols = e.Symbols[:maxSymbols]
	}
	e.Imports = uniq(e.Imports)
	return e
}

func uniq(in []string) []string {
	seen := map[string]bool{}
	out := in[:0]
	for _, s := range in {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// ---- manifests ---------------------------------------------------------------

var (
	reGoMod      = regexp.MustCompile(`(?m)^module\s+"?([^\s"]+)`)
	reTomlName   = regexp.MustCompile(`(?m)^name\s*=\s*["']([^"']+)["']`)
	reYamlName   = regexp.MustCompile(`(?m)^name:\s*["']?([\w.-]+)`)
	rePomParent  = regexp.MustCompile(`(?s)<(parent|dependencies|dependencyManagement|build|profiles)>.*?</(?:parent|dependencies|dependencyManagement|build|profiles)>`)
	rePomArtifac = regexp.MustCompile(`<artifactId>\s*([^<\s]+)\s*</artifactId>`)
)

func manifestName(kind, src string) string {
	first := func(re *regexp.Regexp) string {
		if m := re.FindStringSubmatch(src); m != nil {
			return m[1]
		}
		return ""
	}
	switch kind {
	case "go":
		return first(reGoMod)
	case "npm", "composer":
		var v struct {
			Name string `json:"name"`
		}
		json.Unmarshal([]byte(src), &v)
		return v.Name
	case "maven":
		src = rePomParent.ReplaceAllString(src, "")
		return first(rePomArtifac)
	case "python", "cargo":
		return first(reTomlName)
	case "dart":
		return first(reYamlName)
	}
	return ""
}

var reMarkup = regexp.MustCompile(`<[^>]*>|!\[[^\]]*\]\([^)]*\)|\[!\[.*?\]\([^)]*\)|[*_` + "`" + `]`)

// readmeLead is the first sentence-like line of a README: usually the one
// that says what the module is.
func readmeLead(src string) string {
	fence := false
	var para []string
	for _, line := range append(strings.Split(src, "\n"), "") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "```") {
			fence = !fence
			line = ""
		}
		if fence || line == "" || strings.ContainsAny(line[:1], "#<![|-=>") {
			if text := strings.Join(para, " "); len(text) > 25 {
				return clip(text, 200)
			}
			para = nil
			continue
		}
		if line = strings.TrimSpace(reMarkup.ReplaceAllString(line, "")); line != "" {
			para = append(para, line)
		}
	}
	return ""
}

func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

// ---- Go ------------------------------------------------------------------------

func extractGo(e *Extract, src []byte) {
	fset := token.NewFileSet()
	f, _ := parser.ParseFile(fset, "", src, parser.SkipObjectResolution)
	if f == nil {
		return
	}
	if f.Name != nil {
		e.Pkg = f.Name.Name
	}
	line := func(p token.Pos) int { return fset.Position(p).Line }
	for _, im := range f.Imports {
		e.Imports = append(e.Imports, strings.Trim(im.Path.Value, "`\""))
	}
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			s := Symbol{Name: d.Name.Name, Kind: "func", Line: line(d.Pos()), End: line(d.End()), Exported: d.Name.IsExported()}
			if d.Recv != nil && len(d.Recv.List) > 0 {
				s.Kind = "method"
				t := d.Recv.List[0].Type
				for {
					switch x := t.(type) {
					case *ast.StarExpr:
						t = x.X
						continue
					case *ast.IndexExpr:
						t = x.X
						continue
					case *ast.IndexListExpr:
						t = x.X
						continue
					case *ast.Ident:
						s.In = x.Name
					}
					break
				}
			}
			var b strings.Builder
			if printer.Fprint(&b, fset, d.Type) == nil {
				s.Sig = signature(d.Name.Name + strings.TrimPrefix(b.String(), "func"))
			}
			e.Symbols = append(e.Symbols, s)
		case *ast.GenDecl:
			for _, sp := range d.Specs {
				switch sp := sp.(type) {
				case *ast.TypeSpec:
					kind := "type"
					switch sp.Type.(type) {
					case *ast.StructType:
						kind = "struct"
					case *ast.InterfaceType:
						kind = "interface"
					}
					e.Symbols = append(e.Symbols, Symbol{Name: sp.Name.Name, Kind: kind, Line: line(sp.Pos()), End: line(sp.End()), Exported: sp.Name.IsExported()})
				case *ast.ValueSpec:
					kind := "var"
					if d.Tok == token.CONST {
						kind = "const"
					}
					for _, n := range sp.Names {
						if n.Name != "_" {
							e.Symbols = append(e.Symbols, Symbol{Name: n.Name, Kind: kind, Line: line(n.Pos()), End: line(sp.End()), Exported: n.IsExported()})
						}
					}
				}
			}
		}
	}
}

func signature(s string) string { return clip(strings.Join(strings.Fields(s), " "), maxSignature) }

// ---- masking -------------------------------------------------------------------

// mask blanks comments, and in the first result the contents of strings too,
// keeping every newline so line numbers hold. Declarations are looked for in
// the first — which is also why no string literal can reach a signature —
// and imports in the second.
func mask(src, lang string) (code, plain string) {
	b, p := []byte(src), []byte(src)
	hash := lang == "python" || lang == "ruby" || lang == "php"
	slash := lang != "python" && lang != "ruby"
	triple := lang == "python" || lang == "java" || lang == "kotlin" || lang == "scala" || lang == "swift" || lang == "csharp" || lang == "dart"
	js := lang == "js" || lang == "ts"
	blank := func(buf []byte, from, to int) {
		for i := from; i < to && i < len(buf); i++ {
			if buf[i] != '\n' {
				buf[i] = ' '
			}
		}
	}
	n := len(src)
	var prev byte // last significant character, to tell a regex from a division
	for i := 0; i < n; {
		c := src[i]
		switch {
		case slash && c == '/' && i+1 < n && src[i+1] == '/', hash && c == '#' && !(lang == "php" && i+1 < n && src[i+1] == '['):
			j := i
			for j < n && src[j] != '\n' {
				j++
			}
			blank(b, i, j)
			blank(p, i, j)
			i = j
			continue
		case slash && c == '/' && i+1 < n && src[i+1] == '*':
			j := strings.Index(src[i+2:], "*/")
			if j < 0 {
				j = n
			} else {
				j += i + 4
			}
			blank(b, i, j)
			blank(p, i, j)
			i = j
			continue
		case triple && (c == '"' || c == '\'') && strings.HasPrefix(src[i:], strings.Repeat(string(c), 3)):
			q := src[i : i+3]
			j := strings.Index(src[i+3:], q)
			if j < 0 {
				j = n
			} else {
				j += i + 6
			}
			blank(b, i, j)
			if lang == "python" {
				blank(p, i, j) // docstrings mention imports in prose
			}
			i = j
			prev = '"'
			continue
		case js && c == '`':
			j := templateEnd(src, i)
			blank(b, i+1, j-1)
			i = j
			prev = '"'
			continue
		case js && c == '/' && (prev == 0 || strings.IndexByte("(,=:[!&|?{};+>", prev) >= 0):
			// a regex literal: runs to an unescaped slash outside a class
			j, class, ok := i+1, false, false
			for ; j < n && src[j] != '\n'; j++ {
				if src[j] == '\\' {
					j++
				} else if src[j] == '[' {
					class = true
				} else if src[j] == ']' {
					class = false
				} else if src[j] == '/' && !class {
					ok = true
					break
				}
			}
			if ok {
				blank(b, i+1, j)
				blank(p, i+1, j)
				i = j + 1
				prev = '"'
				continue
			}
		case c == '"' || c == '\'':
			if c == '\'' && lang == "rust" {
				// 'a is a lifetime; 'x' and '\n' are characters
				if !(i+2 < n && (src[i+1] == '\\' || src[i+2] == '\'')) {
					i++
					continue
				}
			}
			j := i + 1
			for j < n && src[j] != c && src[j] != '\n' {
				if src[j] == '\\' {
					j++
				}
				j++
			}
			if j > n {
				j = n
			}
			blank(b, i+1, j)
			if j < n && src[j] == c {
				j++
			}
			i = j
			prev = '"'
			continue
		}
		if c != ' ' && c != '\t' && c != '\r' {
			if c != '\n' {
				prev = c
			}
		}
		i++
	}
	return string(b), string(p)
}

// templateEnd returns the index just past a JS template literal, following
// nested ${ … } expressions.
func templateEnd(src string, i int) int {
	for i++; i < len(src); i++ {
		switch src[i] {
		case '\\':
			i++
		case '`':
			return i + 1
		case '$':
			if i+1 < len(src) && src[i+1] == '{' {
				depth := 0
				for i++; i < len(src); i++ {
					if src[i] == '{' {
						depth++
					} else if src[i] == '}' {
						if depth--; depth == 0 {
							break
						}
					} else if src[i] == '`' {
						i = templateEnd(src, i) - 1
					}
				}
			}
		}
	}
	return len(src)
}

// ---- brace languages -------------------------------------------------------------

// decl recognises one kind of declaration on a line. The name is the last
// capture group; "where" limits it to the top level or to a type's body.
type decl struct {
	re    *regexp.Regexp
	kind  string
	scope byte // 'c' opens a container, 'f' a body whose insides are ignored
	where byte // 0 anywhere, 't' top level, 'm' inside a type
}

func d(kind string, scope, where byte, re string) decl {
	return decl{regexp.MustCompile(re), kind, scope, where}
}

var jsDecls = []decl{
	d("class", 'c', 0, `^\s*(?:export\s+)?(?:default\s+)?(?:declare\s+)?(?:abstract\s+)?class\s+([\w$]+)`),
	d("interface", 'f', 0, `^\s*(?:export\s+)?(?:default\s+)?(?:declare\s+)?interface\s+([\w$]+)`),
	d("enum", 'f', 0, `^\s*(?:export\s+)?(?:declare\s+)?(?:const\s+)?enum\s+([\w$]+)`),
	d("type", 'f', 0, `^\s*(?:export\s+)?(?:declare\s+)?type\s+([\w$]+)[^=]*=`),
	d("namespace", 'c', 0, `^\s*(?:export\s+)?(?:declare\s+)?(?:namespace|module)\s+([\w$.]+)\s*\{`),
	d("func", 'f', 0, `^\s*(?:export\s+)?(?:default\s+)?(?:declare\s+)?(?:async\s+)?function\s*\*?\s*([\w$]+)`),
	d("func", 'f', 't', `^\s*(?:export\s+)?(?:const|let|var)\s+([\w$]+)\s*(?::[^=]+)?=\s*(?:async\s*)?(?:function\b|\([^)]*\)\s*(?::[^=]+)?=>|[\w$]+\s*=>|\($)`),
	d("const", 'f', 't', `^\s*(?:export\s+)?(?:const|let|var)\s+([\w$]+)\s*(?::[^=]+)?(?:=|;|$)`),
	d("method", 'f', 'm', `^\s*(?:(?:public|private|protected|static|readonly|override|abstract|async|get|set)\s+)*\*?(#?[\w$]+)\s*(?:<[^>]*>)?\([^;]*$`),
	d("method", 'f', 'm', `^\s*(?:(?:public|private|protected|static|readonly)\s+)*(#?[\w$]+)\s*(?::[^=]+)?=\s*(?:async\s*)?\([^)]*\)[^=]*=>`),
}

const jvmMods = `(?:(?:public|protected|private|internal|static|final|abstract|sealed|non-sealed|open|data|inner|override|suspend|inline|operator|infix|tailrec|external|synchronized|default|native|strictfp|partial|virtual|async|extern|unsafe|readonly|new|implicit|lazy|case|expect|actual|required|convenience|fileprivate|mutating|final|dynamic|indirect|enum|annotation|companion|value|fun)\s+)*`

var decls = map[string][]decl{
	"js": jsDecls, "ts": jsDecls,
	"java": {
		d("class", 'c', 0, `^\s*`+jvmMods+`(?:class|record)\s+(\w+)`),
		d("interface", 'c', 0, `^\s*`+jvmMods+`@?interface\s+(\w+)`),
		d("enum", 'c', 0, `^\s*(?:(?:public|protected|private|static|final)\s+)*enum\s+(\w+)`),
		d("method", 'f', 'm', `^\s*`+jvmMods+`(?:<[^(]+>\s+)?[\w.]+(?:<[^(]*>)?(?:\[\])*\s+(\w+)\s*\(`),
		d("method", 'f', 'm', `^\s*(?:public|protected|private)\s+(\w+)\s*\(`),
	},
	"kotlin": {
		d("interface", 'c', 0, `^\s*`+jvmMods+`interface\s+(\w+)`),
		d("class", 'c', 0, `^\s*`+jvmMods+`(?:class|object)\s+(\w+)`),
		d("func", 'f', 0, `^\s*`+jvmMods+`fun\s+(?:<[^>]+>\s*)?(?:[\w<>?, ]+\.)?(\w+)\s*\(`),
		d("const", 'f', 't', `^\s*`+jvmMods+`(?:const\s+)?va[lr]\s+(\w+)`),
	},
	"scala": {
		d("class", 'c', 0, `^\s*`+jvmMods+`(?:class|object|trait|enum)\s+(\w+)`),
		d("func", 'f', 0, `^\s*`+jvmMods+`def\s+(\w+)`),
	},
	"csharp": {
		d("namespace", 'c', 0, `^\s*namespace\s+([\w.]+)\s*(?:\{|$)`),
		d("interface", 'c', 0, `^\s*`+jvmMods+`interface\s+(\w+)`),
		d("class", 'c', 0, `^\s*`+jvmMods+`(?:class|struct|record(?:\s+(?:class|struct))?)\s+(\w+)`),
		d("enum", 'f', 0, `^\s*(?:(?:public|internal|private|protected)\s+)*enum\s+(\w+)`),
		d("method", 'f', 'm', `^\s*`+jvmMods+`[\w.]+(?:<[^(]*>)?(?:\[\])*\??\s+(\w+)\s*(?:<[^>]*>)?\(`),
		d("method", 'f', 'm', `^\s*(?:public|protected|private|internal)\s+(\w+)\s*\(`),
	},
	"rust": {
		d("struct", 'f', 0, `^\s*(?:pub(?:\([^)]*\))?\s+)?(?:struct|union)\s+(\w+)`),
		d("enum", 'f', 0, `^\s*(?:pub(?:\([^)]*\))?\s+)?enum\s+(\w+)`),
		d("trait", 'c', 0, `^\s*(?:pub(?:\([^)]*\))?\s+)?(?:unsafe\s+)?trait\s+(\w+)`),
		d("impl", 'c', 0, `^\s*(?:unsafe\s+)?impl(?:<.*?>)?\s+(?:[^{]*?\s+for\s+)?&?(?:\w+::)*(\w+)`),
		d("func", 'f', 0, `^\s*(?:pub(?:\([^)]*\))?\s+)?(?:const\s+)?(?:async\s+)?(?:unsafe\s+)?(?:extern\s+"[^"]*"\s+)?fn\s+(\w+)`),
		d("type", 'f', 't', `^\s*(?:pub(?:\([^)]*\))?\s+)?type\s+(\w+)`),
		d("const", 'f', 't', `^\s*(?:pub(?:\([^)]*\))?\s+)?(?:const|static)\s+(?:mut\s+)?(\w+)\s*:`),
		d("module", 'c', 0, `^\s*(?:pub(?:\([^)]*\))?\s+)?mod\s+(\w+)\s*\{`),
	},
	"php": {
		d("class", 'c', 0, `^\s*(?:(?:abstract|final|readonly)\s+)*(?:class|trait|enum)\s+(\w+)`),
		d("interface", 'c', 0, `^\s*interface\s+(\w+)`),
		d("func", 'f', 0, `^\s*(?:(?:public|protected|private|static|abstract|final)\s+)*function\s+&?(\w+)`),
	},
	"swift": {
		d("class", 'c', 0, `^\s*(?:@\w+\s+)*`+jvmMods+`(?:class|struct|actor|enum|extension)\s+(\w+)`),
		d("interface", 'c', 0, `^\s*`+jvmMods+`protocol\s+(\w+)`),
		d("func", 'f', 0, `^\s*(?:@\w+\s+)*`+jvmMods+`(?:class\s+)?func\s+(\w+)`),
	},
	"dart": {
		d("class", 'c', 0, `^\s*(?:(?:abstract|sealed|base|final|interface)\s+)*(?:class|mixin|extension|enum)\s+(\w+)`),
		d("func", 'f', 0, `^\s*(?:(?:static|external)\s+)*(?:[\w<>?,\[\]]+\s+)(\w+)\s*\([^;]*$`),
	},
	"c": {
		d("class", 'c', 0, `^\s*(?:template\s*<.*>\s*)?(?:class|struct|union)\s+(?:[A-Z_]+\s+)?(\w+)[^;()]*$`),
		d("enum", 'f', 0, `^\s*(?:typedef\s+)?enum\s+(?:class\s+)?(\w+)`),
		d("namespace", 'c', 0, `^\s*namespace\s+([\w:]+)`),
		d("func", 'f', 't', `^[A-Za-z_][\w\s*&:<>,]*?[\s*&]((?:\w+::)*~?\w+)\s*\([^;]*$`),
	},
	"proto": {
		d("service", 'c', 0, `^\s*service\s+(\w+)`),
		d("message", 'f', 0, `^\s*message\s+(\w+)`),
		d("enum", 'f', 0, `^\s*enum\s+(\w+)`),
		d("rpc", 'f', 0, `^\s*rpc\s+(\w+)`),
	},
}

var notNames = map[string]bool{
	"if": true, "for": true, "while": true, "switch": true, "catch": true, "return": true, "function": true,
	"else": true, "do": true, "try": true, "throw": true, "super": true, "await": true, "sizeof": true,
	"using": true, "lock": true, "foreach": true, "when": true, "case": true, "defined": true, "synchronized": true,
}

var (
	reAnnotation = regexp.MustCompile(`^(\s*)(?:@\w[\w.]*(?:\([^)]*\))?\s+)+|^(\s*)(?:\[[^\]]*\]\s*)+`)
	reStmtStart  = regexp.MustCompile(`^\s*(?:return|new|throw|else|await|yield|case|goto|delete)\b`)
	reExported   = map[string]*regexp.Regexp{
		"js": regexp.MustCompile(`^\s*export\b`), "ts": regexp.MustCompile(`^\s*export\b`),
		"java": regexp.MustCompile(`\bpublic\b`), "csharp": regexp.MustCompile(`\bpublic\b`),
		"rust": regexp.MustCompile(`^\s*pub\b`), "swift": regexp.MustCompile(`\b(?:public|open)\b`),
	}
	rePrivate = regexp.MustCompile(`\b(?:private|protected|fileprivate|internal|static)\b`)
)

type scope struct {
	kind byte // 'c' container, 'f' body, 'o' anything else
	name string
	sym  int
}

func extractBraces(e *Extract, src string) {
	code, plain := mask(src, e.Lang)
	rules := decls[e.Lang]
	var stack []scope
	type pend struct {
		kind  byte
		name  string
		sym   int
		paren int
	}
	var pending *pend
	paren := 0
	closeSym := func(s scope, line int) {
		if s.sym >= 0 {
			e.Symbols[s.sym].End = line
		}
	}
	lines := strings.Split(code, "\n")
	for li, line := range lines {
		text := line
		if e.Lang == "java" || e.Lang == "kotlin" || e.Lang == "csharp" || e.Lang == "scala" || e.Lang == "swift" {
			text = reAnnotation.ReplaceAllString(line, "$1$2")
		}
		inType, body, other := false, false, 0
		for _, s := range stack {
			switch s.kind {
			case 'f':
				body = true
			case 'o':
				other++
			}
		}
		if len(stack) > 0 && stack[len(stack)-1].kind == 'c' {
			inType = true
		}
		var m []string
		var hit *decl
		if text != "" && !reStmtStart.MatchString(text) {
			atMargin := text[0] != ' ' && text[0] != '\t'
			for i := range rules {
				r := &rules[i]
				// A declaration at the margin is top level whatever the
				// brace count believes, which stops one misread brace
				// from hiding the rest of a file.
				if atMargin && r.where != 'm' {
					if m = r.re.FindStringSubmatch(text); m != nil {
						hit = r
						if (body || other > 0) && r.where != 't' {
							for _, s := range stack {
								closeSym(s, li)
							}
							stack, paren, inType, body, other = nil, 0, false, false, 0
						}
						break
					}
					continue
				}
				if r.where == 'm' && !inType {
					continue
				}
				if r.where == 't' && inType && stack[len(stack)-1].sym >= 0 && e.Symbols[stack[len(stack)-1].sym].Kind != "namespace" {
					continue
				}
				if m = r.re.FindStringSubmatch(text); m != nil {
					hit = r
					break
				}
			}
			if hit != nil && (body || other > 1 || paren > other || notNames[m[len(m)-1]]) {
				hit = nil
			}
		}
		if hit != nil {
			name := m[len(m)-1]
			s := Symbol{Name: name, Kind: hit.kind, Line: li + 1}
			for i := len(stack) - 1; i >= 0; i-- {
				if stack[i].kind == 'c' && stack[i].sym >= 0 && e.Symbols[stack[i].sym].Kind != "namespace" {
					s.In = stack[i].name
					break
				}
			}
			if s.In != "" && s.Kind == "func" {
				s.Kind = "method"
			}
			if re := reExported[e.Lang]; re != nil {
				s.Exported = re.MatchString(text)
			} else {
				s.Exported = !rePrivate.MatchString(text)
			}
			if hit.kind != "const" {
				sig, _, _ := strings.Cut(text, "{")
				s.Sig = signature(strings.TrimSuffix(strings.TrimSpace(sig), ";"))
			}
			if e.Lang == "c" && strings.Contains(name, "::") {
				i := strings.LastIndex(name, "::")
				s.In, s.Name, s.Kind = name[:i], name[i+2:], "method"
			}
			e.Symbols = append(e.Symbols, s)
			pending = &pend{hit.scope, name, len(e.Symbols) - 1, paren}
		}
		for i := 0; i < len(line); i++ {
			switch line[i] {
			case '(', '[':
				paren++
			case ')', ']':
				if paren > 0 {
					paren--
				}
			case ';':
				if pending != nil && paren == pending.paren {
					e.Symbols[pending.sym].End = li + 1
					pending = nil
				}
			case '{':
				switch {
				case pending != nil && paren == pending.paren:
					stack = append(stack, scope{pending.kind, pending.name, pending.sym})
					pending = nil
				case pending != nil:
					stack = append(stack, scope{'f', "", -1})
				default:
					stack = append(stack, scope{'o', "", -1})
				}
			case '}':
				if n := len(stack); n > 0 {
					closeSym(stack[n-1], li+1)
					stack = stack[:n-1]
				}
			}
		}
	}
	for _, s := range stack {
		closeSym(s, len(lines))
	}
	// An impl block names a type defined elsewhere; keep its methods, not it.
	kept := e.Symbols[:0]
	for _, s := range e.Symbols {
		if s.Kind == "impl" || (s.Kind == "namespace" && e.Lang == "csharp") {
			continue
		}
		if s.End < s.Line {
			s.End = s.Line
		}
		kept = append(kept, s)
	}
	e.Symbols = kept
	importsOf(e, plain)
}

// ---- indentation languages -----------------------------------------------------

var (
	rePyDef   = regexp.MustCompile(`^(\s*)(?:async\s+)?(def|class)\s+(\w+)(.*)`)
	rePyConst = regexp.MustCompile(`^([A-Z][A-Z0-9_]{2,})\s*(?::[^=]+)?=[^=]`)
	reRbDef   = regexp.MustCompile(`^(\s*)(def|class|module)\s+(?:self\.)?([\w:?!]+)(.*)`)
)

func extractIndented(e *Extract, src string) {
	code, plain := mask(src, e.Lang)
	re := rePyDef
	if e.Lang == "ruby" {
		re = reRbDef
	}
	type open struct {
		indent, sym int
		def         bool
	}
	var stack []open
	last := 0 // last non-blank line, where a block ends
	lines := strings.Split(code, "\n")
	paren := 0
	for li, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " \t"))
		if paren == 0 {
			for len(stack) > 0 && indent <= stack[len(stack)-1].indent {
				if e.Lang == "ruby" && trimmed == "end" && indent == stack[len(stack)-1].indent {
					last = li + 1
				}
				e.Symbols[stack[len(stack)-1].sym].End = last
				stack = stack[:len(stack)-1]
			}
			if m := re.FindStringSubmatch(line); m != nil {
				nested := len(stack) > 0 && stack[len(stack)-1].def
				if !nested {
					s := Symbol{Name: m[3], Kind: "func", Line: li + 1, End: li + 1, Exported: !strings.HasPrefix(m[3], "_")}
					if m[2] != "def" {
						s.Kind = m[2]
					}
					if len(stack) > 0 {
						s.In = e.Symbols[stack[len(stack)-1].sym].Name
						if s.Kind == "func" {
							s.Kind = "method"
						}
					}
					s.Sig = signature(strings.TrimSuffix(strings.TrimSpace(line), ":"))
					e.Symbols = append(e.Symbols, s)
					stack = append(stack, open{indent, len(e.Symbols) - 1, m[2] == "def"})
				}
			} else if m := rePyConst.FindStringSubmatch(line); m != nil {
				e.Symbols = append(e.Symbols, Symbol{Name: m[1], Kind: "const", Line: li + 1, End: li + 1, Exported: true})
			}
		}
		paren += strings.Count(line, "(") + strings.Count(line, "[") + strings.Count(line, "{") -
			strings.Count(line, ")") - strings.Count(line, "]") - strings.Count(line, "}")
		if paren < 0 {
			paren = 0
		}
		last = li + 1
	}
	for _, o := range stack {
		e.Symbols[o.sym].End = last
	}
	importsOf(e, plain)
}

var reSQL = regexp.MustCompile("(?im)^\\s*create\\s+(?:or\\s+replace\\s+)?(?:global\\s+temporary\\s+|temp(?:orary)?\\s+|unlogged\\s+|materialized\\s+)?(table|view|function|procedure|type|trigger)\\s+(?:if\\s+not\\s+exists\\s+)?([\\w.\"`]+)")

func extractSQL(e *Extract, src string) {
	for _, m := range reSQL.FindAllStringSubmatchIndex(src, -1) {
		name := strings.Trim(strings.NewReplacer(`"`, "", "`", "").Replace(src[m[4]:m[5]]), ".")
		line := strings.Count(src[:m[2]], "\n") + 1
		e.Symbols = append(e.Symbols, Symbol{Name: name, Kind: strings.ToLower(src[m[2]:m[3]]), Line: line, End: line, Exported: true})
	}
}

// ---- imports -------------------------------------------------------------------

var (
	reJSImport  = regexp.MustCompile(`(?m)(?:^|[;\s])(?:import|export)\s[^;'"` + "`" + `]*?\bfrom\s*['"]([^'"\n]+)['"]|(?:^|[;\s])import\s*['"]([^'"\n]+)['"]|\b(?:require|import)\(\s*['"]([^'"\n]+)['"]\s*\)`)
	rePyImport  = regexp.MustCompile(`(?m)^\s*import\s+([^\n]+)`)
	rePyFrom    = regexp.MustCompile(`(?m)^\s*from\s+([.\w]+)\s+import\s+(\([^)]*\)|[^\n]+)`)
	reDotImport = regexp.MustCompile(`(?m)^\s*import\s+(static\s+)?([\w.]+(?:\.\*|\._)?)`)
	rePackage   = regexp.MustCompile(`(?m)^\s*package\s+([\w.]+)`)
	reCSUsing   = regexp.MustCompile(`(?m)^\s*(?:global\s+)?using\s+(?:static\s+)?(?:\w+\s*=\s*)?([\w.]+)\s*;`)
	reCSNs      = regexp.MustCompile(`(?m)^\s*namespace\s+([\w.]+)`)
	reRustUse   = regexp.MustCompile(`(?m)^\s*(?:pub(?:\([^)]*\))?\s+)?use\s+([\w:]+)`)
	reRustMod   = regexp.MustCompile(`(?m)^\s*(?:pub(?:\([^)]*\))?\s+)?mod\s+(\w+)\s*;`)
	reRbReq     = regexp.MustCompile(`(?m)^\s*(require|require_relative)\s*\(?\s*['"]([^'"]+)['"]`)
	rePhpUse    = regexp.MustCompile(`(?m)^\s*use\s+(?:function\s+|const\s+)?\\?([\w\\]+)`)
	rePhpNs     = regexp.MustCompile(`(?m)^\s*namespace\s+([\w\\]+)`)
	reCInclude  = regexp.MustCompile(`(?m)^\s*#\s*include\s*"([^"]+)"`)
	reDartImp   = regexp.MustCompile(`(?m)^\s*(?:import|export|part)\s+['"]([^'"]+)['"]`)
	reProtoImp  = regexp.MustCompile(`(?m)^\s*import\s+(?:public\s+|weak\s+)?"([^"]+)"`)
)

func importsOf(e *Extract, src string) {
	each := func(re *regexp.Regexp, fn func(m []string)) {
		for _, m := range re.FindAllStringSubmatch(src, -1) {
			fn(m)
		}
	}
	add := func(s string) { e.Imports = append(e.Imports, s) }
	first := func(re *regexp.Regexp) string {
		if m := re.FindStringSubmatch(src); m != nil {
			return m[1]
		}
		return ""
	}
	switch e.Lang {
	case "js", "ts":
		each(reJSImport, func(m []string) { add(m[1] + m[2] + m[3]) })
	case "python":
		each(rePyImport, func(m []string) {
			for _, part := range strings.Split(m[1], ",") {
				if f := strings.Fields(part); len(f) > 0 {
					add(f[0])
				}
			}
		})
		each(rePyFrom, func(m []string) {
			for _, part := range strings.Split(strings.Trim(m[2], "() \r\n"), ",") {
				if f := strings.Fields(part); len(f) > 0 {
					add(m[1] + "#" + f[0])
				}
			}
		})
	case "java", "kotlin", "scala":
		e.Pkg = first(rePackage)
		each(reDotImport, func(m []string) {
			imp := strings.Replace(m[2], "._", ".*", 1)
			if m[1] != "" { // import static a.B.c: the type is a.B
				if i := strings.LastIndexByte(imp, '.'); i > 0 {
					imp = imp[:i]
				}
			}
			add(imp)
		})
	case "csharp":
		e.Pkg = first(reCSNs)
		each(reCSUsing, func(m []string) { add(m[1]) })
	case "rust":
		each(reRustUse, func(m []string) { add(strings.TrimSuffix(m[1], "::")) })
		each(reRustMod, func(m []string) { add("mod:" + m[1]) })
	case "ruby":
		each(reRbReq, func(m []string) {
			if m[1] == "require_relative" {
				add("./" + m[2])
			} else {
				add(m[2])
			}
		})
	case "php":
		e.Pkg = strings.ReplaceAll(first(rePhpNs), `\`, ".")
		each(rePhpUse, func(m []string) { add(strings.ReplaceAll(m[1], `\`, ".")) })
	case "c":
		each(reCInclude, func(m []string) { add(m[1]) })
	case "dart":
		each(reDartImp, func(m []string) { add(m[1]) })
	case "proto":
		e.Pkg = first(rePackage)
		each(reProtoImp, func(m []string) { add(m[1]) })
	}
	sort.Strings(e.Imports)
}
