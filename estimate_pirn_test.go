package loom_test

// Soundness law 24's other half (the review of roadmap 12, B6). MostOf
// bounds a run from three things it assumes of pirn: an ask makes one
// request a try; an agent, act or skill step makes at most pirn.MaxTurns;
// and Claude writes at most pirn.MaxTokens in answer to each.
// TestLaw_MostBoundsEveryRun draws its runs from those same limits, so it
// can't notice pirn doing more. This file reads pirn itself.

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/heedle-ai/loom"
	"github.com/heedle-ai/pirn"
)

// asksOf is what a pirn step's code may ask of Claude, read from the
// package's source in dir (its tests left out): a list of everything
// that is not as MostOf assumes, empty if all is.
//
// MostOf assumes, and this checks:
//
//   - Claude is asked in two places only: Claude.Ask (an ask step) and
//     Agent.ask (one turn of an agent, act or skill step).
//   - Every request's MaxTokens is the constant MaxTokens.
//   - Claude.Ask asks once, in no loop, and nothing calls Ask in a loop.
//   - Agent.ask returns at the first answer: its loop only tries again
//     when Claude didn't answer (rate limits), which writes no tokens.
//   - Agent.ask is called in two places only, Agent.Run and Act.Run, once
//     in each, in a loop that counts turns from 1, is in no other loop,
//     never changes the count itself, and can't start a turn past
//     MaxTurns: its condition is turn <= MaxTurns, or it breaks when
//     turn == MaxTurns and only goes round early where turn < MaxTurns.
func asksOf(dir string) ([]string, error) {
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, dir, func(fi fs.FileInfo) bool { return !strings.HasSuffix(fi.Name(), "_test.go") }, 0)
	if err != nil {
		return nil, err
	}
	var problems []string
	say := func(pos token.Pos, format string, args ...any) {
		p := fset.Position(pos)
		problems = append(problems, fmt.Sprintf("%s:%d: %s", filepath.Base(p.Filename), p.Line, fmt.Sprintf(format, args...)))
	}
	isIdent := func(e ast.Expr, name string) bool {
		id, ok := e.(*ast.Ident)
		return ok && id.Name == name
	}
	// calls to x.name(...): the selector's last name.
	callOf := func(n ast.Node, name string) (*ast.CallExpr, bool) {
		c, ok := n.(*ast.CallExpr)
		if !ok {
			return nil, false
		}
		sel, ok := c.Fun.(*ast.SelectorExpr)
		return c, ok && sel.Sel.Name == name
	}
	isLoop := func(n ast.Node) bool {
		switch n.(type) {
		case *ast.ForStmt, *ast.RangeStmt:
			return true
		}
		return false
	}
	// conjuncts of a && b && c.
	var conjuncts func(e ast.Expr) []ast.Expr
	conjuncts = func(e ast.Expr) []ast.Expr {
		if p, ok := e.(*ast.ParenExpr); ok {
			return conjuncts(p.X)
		}
		if b, ok := e.(*ast.BinaryExpr); ok && b.Op == token.LAND {
			return append(conjuncts(b.X), conjuncts(b.Y)...)
		}
		return []ast.Expr{e}
	}
	compares := func(e ast.Expr, x string, op token.Token, y string) bool {
		b, ok := e.(*ast.BinaryExpr)
		return ok && b.Op == op && isIdent(b.X, x) && isIdent(b.Y, y)
	}

	news, asks := map[string]int{}, map[string]int{}
	for _, pkg := range pkgs {
		for _, file := range pkg.Files {
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Body == nil {
					continue
				}
				name := fn.Name.Name
				if fn.Recv != nil && len(fn.Recv.List) == 1 {
					t := fn.Recv.List[0].Type
					if s, ok := t.(*ast.StarExpr); ok {
						t = s.X
					}
					if id, ok := t.(*ast.Ident); ok {
						name = id.Name + "." + name
					}
				}
				var stack []ast.Node
				ast.Inspect(fn.Body, func(n ast.Node) bool {
					if n == nil {
						stack = stack[:len(stack)-1]
						return true
					}
					stack = append(stack, n)
					loops := 0
					for _, s := range stack[:len(stack)-1] {
						if isLoop(s) {
							loops++
						}
					}
					if kv, ok := n.(*ast.KeyValueExpr); ok && isIdent(kv.Key, "MaxTokens") && !isIdent(kv.Value, "MaxTokens") {
						say(kv.Pos(), "%s asks for an answer of some other length than MaxTokens", name)
					}
					if c, ok := callOf(n, "New"); ok {
						if sel, ok := c.Fun.(*ast.SelectorExpr).X.(*ast.SelectorExpr); ok && sel.Sel.Name == "Messages" {
							news[name]++
							switch {
							case name == "Claude.Ask" && loops > 0:
								say(c.Pos(), "Claude.Ask asks Claude in a loop: an ask may make more than one request a try")
							case name == "Agent.ask" && !returnsAtTheFirstAnswer(stack):
								say(c.Pos(), "Agent.ask doesn't return at Claude's first answer: a turn may be more than one answered request")
							}
						}
					}
					if c, ok := callOf(n, "Ask"); ok && loops > 0 {
						say(c.Pos(), "%s calls Ask in a loop: an ask may make more than one request a try", name)
					}
					if c, ok := callOf(n, "ask"); ok {
						asks[name]++
						var loop *ast.ForStmt
						for _, s := range stack {
							if f, ok := s.(*ast.ForStmt); ok && loop == nil {
								loop = f
							}
						}
						switch {
						case loops != 1 || loop == nil:
							say(c.Pos(), "%s asks for a turn inside %d loops, want the one loop that counts turns", name, loops)
						default:
							for _, why := range turnLoop(loop, isIdent, conjuncts, compares) {
								say(loop.Pos(), "%s's loop of turns %s", name, why)
							}
						}
					}
					return true
				})
			}
		}
	}
	for what, got := range map[string]map[string]int{"asks Claude (Messages.New)": news, "asks for a turn (Agent.ask)": asks} {
		want := map[string]int{"Claude.Ask": 1, "Agent.ask": 1}
		if strings.Contains(what, "turn") {
			want = map[string]int{"Agent.Run": 1, "Act.Run": 1}
		}
		var names []string
		for name := range got {
			names = append(names, name)
		}
		for name := range want {
			if _, ok := got[name]; !ok {
				names = append(names, name)
			}
		}
		sort.Strings(names)
		for _, name := range names {
			if got[name] != want[name] {
				problems = append(problems, fmt.Sprintf("%s %s in %d places; MostOf assumes %d", name, what, got[name], want[name]))
			}
		}
	}
	sort.Strings(problems)
	return problems, nil
}

// returnsAtTheFirstAnswer says whether the call at the top of stack is in
// a loop whose next statement but for a cancel() is
// `if err == nil { ...; return ... }`.
func returnsAtTheFirstAnswer(stack []ast.Node) bool {
	var body *ast.BlockStmt
	var at ast.Stmt
	for i, s := range stack {
		if f, ok := s.(*ast.ForStmt); ok && i+2 < len(stack) && stack[i+1] == ast.Node(f.Body) {
			body, at = f.Body, stack[i+2].(ast.Stmt)
		}
	}
	if body == nil {
		return true // asked once, in no loop
	}
	for i, s := range body.List {
		if s != at {
			continue
		}
		for _, next := range body.List[i+1:] {
			if _, ok := next.(*ast.ExprStmt); ok {
				continue // cancel()
			}
			ifs, ok := next.(*ast.IfStmt)
			if !ok || len(ifs.Body.List) == 0 {
				return false
			}
			cond, ok := ifs.Cond.(*ast.BinaryExpr)
			_, returns := ifs.Body.List[len(ifs.Body.List)-1].(*ast.ReturnStmt)
			x, _ := cond.X.(*ast.Ident)
			y, _ := cond.Y.(*ast.Ident)
			return ok && returns && cond.Op == token.EQL && x != nil && x.Name == "err" && y != nil && y.Name == "nil"
		}
	}
	return false
}

// turnLoop says why loop, which asks Claude for a turn, could run more
// than MaxTurns turns; nothing if it can't.
func turnLoop(loop *ast.ForStmt, isIdent func(ast.Expr, string) bool, conjuncts func(ast.Expr) []ast.Expr, compares func(ast.Expr, string, token.Token, string) bool) []string {
	var why []string
	fromOne := false
	if init, ok := loop.Init.(*ast.AssignStmt); ok && init.Tok == token.DEFINE && len(init.Lhs) == 1 && len(init.Rhs) == 1 && isIdent(init.Lhs[0], "turn") {
		one, ok := init.Rhs[0].(*ast.BasicLit)
		fromOne = ok && one.Value == "1"
	}
	if !fromOne {
		why = append(why, "doesn't start at turn := 1")
	}
	if post, ok := loop.Post.(*ast.IncDecStmt); !ok || post.Tok != token.INC || !isIdent(post.X, "turn") {
		why = append(why, "doesn't count with turn++")
	}
	asks, breaksAtMax := 0, false
	for _, s := range loop.Body.List {
		// if turn == MaxTurns { ...; break }, a statement of the loop itself.
		if ifs, ok := s.(*ast.IfStmt); ok && ifs.Init == nil && compares(ifs.Cond, "turn", token.EQL, "MaxTurns") && len(ifs.Body.List) > 0 {
			if b, ok := ifs.Body.List[len(ifs.Body.List)-1].(*ast.BranchStmt); ok && b.Tok == token.BREAK && b.Label == nil {
				breaksAtMax = true
			}
		}
	}
	early := false // a continue that isn't under turn < MaxTurns
	var walk func(n ast.Node, under bool, inner bool)
	walk = func(n ast.Node, under bool, inner bool) {
		ast.Inspect(n, func(m ast.Node) bool {
			if m == nil || m == n {
				return true
			}
			switch x := m.(type) {
			case *ast.ForStmt, *ast.RangeStmt:
				walk(x, under, true) // its continues are its own
				return false
			case *ast.IfStmt:
				guarded := under
				for _, c := range conjuncts(x.Cond) {
					guarded = guarded || compares(c, "turn", token.LSS, "MaxTurns")
				}
				if x.Init != nil {
					walk(x.Init, under, inner)
				}
				walk(x.Body, guarded, inner)
				if x.Else != nil {
					walk(x.Else, under, inner)
				}
				return false
			case *ast.BranchStmt:
				if x.Tok == token.GOTO || x.Label != nil || (x.Tok == token.CONTINUE && !inner && !under) {
					early = true
				}
			case *ast.AssignStmt:
				for _, l := range x.Lhs {
					if isIdent(l, "turn") {
						why = append(why, "changes turn itself")
					}
				}
			case *ast.IncDecStmt:
				if isIdent(x.X, "turn") {
					why = append(why, "changes turn itself")
				}
			case *ast.UnaryExpr:
				if x.Op == token.AND && isIdent(x.X, "turn") {
					why = append(why, "hands turn to something that could change it")
				}
			case *ast.CallExpr:
				if sel, ok := x.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "ask" {
					asks++
				}
			}
			return true
		})
	}
	walk(loop.Body, false, false)
	if asks != 1 {
		why = append(why, fmt.Sprintf("asks for %d turns each time round", asks))
	}
	if !compares(loop.Cond, "turn", token.LEQ, "MaxTurns") && (!breaksAtMax || early) {
		why = append(why, "can start a turn past MaxTurns: its condition isn't turn <= MaxTurns, and it doesn't both break when turn == MaxTurns and go round early only where turn < MaxTurns")
	}
	return why
}

// A step's code as MostOf assumes it, in little: what asksOf accepts.
const asksAsAssumed = `package pirn

const (
	MaxTurns  = 30
	MaxTokens = 4096
)

type Claude struct{}
type Agent struct{}
type Act struct{}
type params struct{ MaxTokens int }
type api struct{ Messages messages }
type messages struct{}

func (messages) New(p params) (string, error) { return "", nil }

func (c Claude) Ask() (string, error) {
	var client api
	return client.Messages.New(params{MaxTokens: MaxTokens})
}

func (a Agent) ask() (string, error) {
	var client api
	p := params{MaxTokens: MaxTokens}
	for try := 1; ; try++ {
		msg, err := client.Messages.New(p)
		if err == nil {
			return msg, nil
		}
		if try == 3 {
			return "", err
		}
	}
}

func (a Agent) Run() error {
	for turn := 1; turn <= MaxTurns; turn++ {
		msg, err := a.ask()
		if err != nil {
			return err
		}
		if msg == "" {
			break
		}
	}
	return nil
}

func (a Act) Run(done bool, taken func() bool) error {
	var ag Agent
	for turn := 1; !done; turn++ {
		msg, err := ag.ask()
		if err != nil {
			return err
		}
		if msg == "" {
			if turn < MaxTurns && taken() {
				continue
			}
			break
		}
		for range msg {
			continue
		}
		if turn == MaxTurns {
			break
		}
	}
	return nil
}
`

// TestLaw_MostAssumesNoLessThanPirnAllows: "at most" is a bound on what
// pirn's steps do, not only on what MostOf says of them. MostOf's limits
// (one request a try for an ask, pirn.MaxTurns for an agent, act or
// skill step, pirn.MaxTokens written in answer to each) are no less than
// pirn's own code allows: pirn's source, read here, asks Claude only in
// the places and loops asksOf names, and a real ask, against a stand-in
// Claude that writes all it may, makes one request for at most
// pirn.MaxTokens, whether it is answered or refused. asksOf is itself
// checked: it accepts a step's code as assumed, and names each way of
// exceeding it. (Soundness law 24.)
func TestLaw_MostAssumesNoLessThanPirnAllows(t *testing.T) {
	// What asksOf must notice, each a change to the code as assumed.
	write := func(src string) string {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "pirn.go"), []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	if got, err := asksOf(write(asksAsAssumed)); err != nil || len(got) != 0 {
		t.Fatalf("the code as assumed: %v %v", got, err)
	}
	for name, change := range map[string][2]string{
		"an answer longer than MaxTokens":      {"p := params{MaxTokens: MaxTokens}", "p := params{MaxTokens: 2 * MaxTokens}"},
		"an ask that asks twice":               {"\treturn client.Messages.New(params{MaxTokens: MaxTokens})", "\tfor i := 0; i < 2; i++ {\n\t\tclient.Messages.New(params{MaxTokens: MaxTokens})\n\t}\n\treturn \"\", nil"},
		"a third place that asks Claude":       {"func (a Agent) Run() error {", "func heal() { var client api; client.Messages.New(params{MaxTokens: MaxTokens}) }\n\nfunc (a Agent) Run() error {"},
		"a turn that is two answers":           {"\t\tif err == nil {\n\t\t\treturn msg, nil\n\t\t}\n", "\t\t_ = msg\n"},
		"more turns than MaxTurns":             {"for turn := 1; turn <= MaxTurns; turn++ {", "for turn := 1; turn <= 2*MaxTurns; turn++ {"},
		"no break at MaxTurns":                 {"\t\tif turn == MaxTurns {\n\t\t\tbreak\n\t\t}\n", ""},
		"going round again at MaxTurns":        {"if turn < MaxTurns && taken() {", "if taken() {"},
		"a turn given back":                    {"\t\tif msg == \"\" {\n\t\t\tbreak\n\t\t}\n", "\t\tif msg == \"\" {\n\t\t\tturn--\n\t\t}\n"},
		"two turns each time round":            {"\t\tmsg, err := ag.ask()\n", "\t\tag.ask()\n\t\tmsg, err := ag.ask()\n"},
		"the whole step run again in a loop":   {"\tfor turn := 1; !done; turn++ {", "\tfor again := 0; again < 2; again++ {\n\tfor turn := 1; !done; turn++ {"},
		"a third step that takes turns":        {"func (a Agent) Run() error {", "func heal(a Agent) {\n\tfor turn := 1; turn <= MaxTurns; turn++ {\n\t\ta.ask()\n\t}\n}\n\nfunc (a Agent) Run() error {"},
		"an ask step's Ask called in a loop":   {"func (a Agent) Run() error {", "func twice(c Claude) {\n\tfor i := 0; i < 2; i++ {\n\t\tc.Ask()\n\t}\n}\n\nfunc (a Agent) Run() error {"},
		"turns counted from somewhere but one": {"for turn := 1; !done; turn++ {", "for turn := -MaxTurns; !done; turn++ {"},
	} {
		src := strings.Replace(asksAsAssumed, change[0], change[1], 1)
		if strings.Contains(change[1], "for again") {
			src = strings.Replace(src, "\t\tif turn == MaxTurns {\n\t\t\tbreak\n\t\t}\n\t}\n", "\t\tif turn == MaxTurns {\n\t\t\tbreak\n\t\t}\n\t}\n\t}\n", 1)
		}
		if src == asksAsAssumed {
			t.Fatalf("%s: the change doesn't apply", name)
		}
		if got, err := asksOf(write(src)); err != nil || len(got) == 0 {
			t.Errorf("%s: asksOf noticed nothing (%v)", name, err)
		}
	}

	// pirn's own source, as this module builds against it.
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/heedle-ai/pirn").Output()
	if err != nil {
		t.Fatalf("go list must find pirn; a guard that can't run must fail, not skip: %v", err)
	}
	problems, err := asksOf(strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range problems {
		t.Errorf("pirn allows more than MostOf assumes: %s", p)
	}

	// MostOf assumes exactly those limits, for exactly pirn's four kinds of step.
	var kinds []string
	for _, k := range loom.ClaudeKinds {
		if !slices.Contains(kinds, k) {
			kinds = append(kinds, k)
		}
	}
	sort.Strings(kinds)
	if fmt.Sprint(kinds) != "[act agent ask skill]" {
		t.Errorf("Claude steps are of kinds %v; this law knows what bounds an act, an agent, an ask and a skill step", kinds)
	}
	p := must(loom.Compile(ctx, claudeRegistry(t), `(par (ask "a") (agent "b") (act "c" "https://c.example.org/") (trip "d"))`))
	m := loom.MostOf(p, "", loom.BuiltinPrices())
	if len(m.Steps) != 4 {
		t.Fatalf("steps %+v", m.Steps)
	}
	for _, s := range m.Steps {
		if want := map[bool]int{true: 1, false: pirn.MaxTurns}[s.Kind == "ask"]; s.Turns != want || s.Requests != s.Attempts*want || s.Output != int64(s.Requests)*pirn.MaxTokens {
			t.Errorf("MostOf assumes %+v; pirn allows %d requests a try, %d tokens each", s, want, pirn.MaxTokens)
		}
	}

	// A real ask, of a Claude that writes all it is allowed, and of one that refuses.
	var mu sync.Mutex
	var asked []int64
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			MaxTokens int64 `json:"max_tokens"`
		}
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &req)
		mu.Lock()
		asked = append(asked, req.MaxTokens)
		code := status
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		if code != http.StatusOK {
			io.WriteString(w, `{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`)
			return
		}
		fmt.Fprintf(w, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-5-5","content":[{"type":"text","text":"and so on"}],"stop_reason":"max_tokens","usage":{"input_tokens":900000,"output_tokens":%d}}`, req.MaxTokens)
	}))
	defer srv.Close()
	claude := pirn.Claude{APIKey: "test-key", BaseURL: srv.URL}
	ans, err := claude.Ask(ctx, pirn.Question{Instruction: "Write as much as you can."})
	if err != nil || len(asked) != 1 || asked[0] != pirn.MaxTokens || ans.OutputTokens > pirn.MaxTokens {
		t.Errorf("an ask made %d requests asking for %v tokens and Claude wrote %d (%v); MostOf assumes 1 request and at most %d tokens", len(asked), asked, ans.OutputTokens, err, pirn.MaxTokens)
	}
	mu.Lock()
	asked, status = nil, http.StatusTooManyRequests
	mu.Unlock()
	if _, err := claude.Ask(ctx, pirn.Question{Instruction: "Write as much as you can."}); err == nil || len(asked) != 1 {
		t.Errorf("a refused ask made %d requests (%v); MostOf assumes one a try, and Temporal tries again", len(asked), err)
	}
}
