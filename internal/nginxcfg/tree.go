package nginxcfg

import (
	"fmt"
	"sort"
	"strings"

	"github.com/tufanbarisyildirim/gonginx/config"
	"github.com/tufanbarisyildirim/gonginx/parser"
)

// Node is the panel's own representation of an nginx directive.
//
// It is deliberately generic — name, params, optional child block — rather than
// a struct per directive. nginx has hundreds of directives across dozens of
// modules; modelling them all would be a losing race, and any directive the
// model did not know about would be silently dropped on save. With a generic
// tree the form UI can offer rich editors for the directives it recognises while
// everything else round-trips untouched.
type Node struct {
	Name     string   `json:"name"`
	Params   []string `json:"params"`
	Comments []string `json:"comments,omitempty"`       // full-line comments above the directive
	Inline   string   `json:"inline_comment,omitempty"` // trailing `# ...` on the same line
	Block    []Node   `json:"block,omitempty"`
	// HasBlock distinguishes `location / {}` (empty block) from `return 404;`
	// (no block). Without it an empty block would render as a bare directive and
	// change meaning.
	HasBlock bool `json:"has_block"`
}

// ParseResult carries the tree plus whatever the parser complained about. A
// parse failure is not fatal: the caller falls back to the raw text editor.
type ParseResult struct {
	Nodes []Node `json:"nodes"`
	Error string `json:"error,omitempty"`
}

// Parse turns config text into a Node tree.
//
// The parser runs with directive validation disabled: third-party modules
// (headers-more, lua, brotli…) use directives it has never heard of, and
// refusing to display a file because of one unknown keyword would make the
// visual editor useless on exactly the servers that need it most.
func Parse(content string) ParseResult {
	p := parser.NewStringParser(content,
		parser.WithSkipValidDirectivesErr(),
		parser.WithSkipValidBlocks("location", "if", "map", "geo", "split_clients", "types", "upstream", "server"),
	)

	cfg, err := p.Parse()
	if err != nil {
		return ParseResult{Error: err.Error()}
	}
	if cfg == nil || cfg.Block == nil {
		return ParseResult{Nodes: []Node{}}
	}
	return ParseResult{Nodes: convertDirectives(cfg.Block.GetDirectives())}
}

func convertDirectives(directives []config.IDirective) []Node {
	directives = inSourceOrder(directives)

	out := make([]Node, 0, len(directives))
	for _, d := range directives {
		if d == nil {
			continue
		}
		node := Node{
			Name:     d.GetName(),
			Params:   parameterValues(d.GetParameters()),
			Comments: normaliseComments(d.GetComment()),
		}
		if inline := d.GetInlineComment(); len(inline) > 0 {
			parts := make([]string, 0, len(inline))
			for _, c := range inline {
				parts = append(parts, strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(c.Value), "#")))
			}
			node.Inline = strings.Join(parts, " ")
		}
		if block := d.GetBlock(); block != nil {
			node.HasBlock = true
			node.Block = convertDirectives(block.GetDirectives())
			// Lua and other opaque blocks expose their body as a code string
			// rather than as directives; keep it verbatim so saving is lossless.
			if len(node.Block) == 0 {
				if code := strings.TrimSpace(block.GetCodeBlock()); code != "" {
					node.Block = []Node{{Name: rawDirective, Params: []string{code}}}
				}
			}
		}
		out = append(out, node)
	}
	return out
}

// inSourceOrder restores the order the directives appear in the file.
//
// gonginx's typed wrappers do not all preserve it: config.Upstream splits its
// `server` lines into a separate slice and appends them *after* every other
// directive, so a round trip through the visual editor would silently rewrite
//
//	server 127.0.0.1:8080;      keepalive 32;
//	keepalive 32;          ->   server 127.0.0.1:8080;
//
// Harmless inside an upstream, but the same rewrite in a block where order is
// semantic would change behaviour, and a save that reshuffles a file the
// operator did not touch destroys trust in the editor either way.
//
// A stable sort on the parser's line numbers puts everything back. It is a
// no-op wherever order was already correct, and one-liners that share a line
// keep their relative order.
func inSourceOrder(directives []config.IDirective) []config.IDirective {
	needsSort := false
	previous := 0
	for _, d := range directives {
		if d == nil {
			continue
		}
		line := d.GetLine()
		// Line 0 means the parser did not record a position; without it there is
		// nothing to sort by, so leave the slice alone.
		if line == 0 {
			return directives
		}
		if line < previous {
			needsSort = true
		}
		previous = line
	}
	if !needsSort {
		return directives
	}

	sorted := make([]config.IDirective, len(directives))
	copy(sorted, directives)
	sort.SliceStable(sorted, func(i, j int) bool {
		return sorted[i].GetLine() < sorted[j].GetLine()
	})
	return sorted
}

// rawDirective marks a node whose single parameter is verbatim text to emit as
// is. Used for block bodies the parser could not decompose.
const rawDirective = "__raw__"

func parameterValues(params []config.Parameter) []string {
	out := make([]string, 0, len(params))
	for _, p := range params {
		out = append(out, p.Value)
	}
	return out
}

func normaliseComments(comments []string) []string {
	if len(comments) == 0 {
		return nil
	}
	out := make([]string, 0, len(comments))
	for _, c := range comments {
		out = append(out, strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(c), "#")))
	}
	return out
}

// Render turns a Node tree back into config text.
//
// We render rather than round-trip through gonginx's dumper because the dumper
// works on its own wrapper types and reconstructing those from arbitrary JSON is
// more failure modes than emitting text. `nginx -t` is the real check either way.
func Render(nodes []Node) string {
	var b strings.Builder
	renderNodes(&b, nodes, 0)
	return b.String()
}

func renderNodes(b *strings.Builder, nodes []Node, depth int) {
	indent := strings.Repeat("    ", depth)
	for i, n := range nodes {
		if n.Name == rawDirective {
			for line := range strings.SplitSeq(paramAt(n.Params, 0), "\n") {
				b.WriteString(indent)
				b.WriteString(line)
				b.WriteByte('\n')
			}
			continue
		}

		for _, c := range n.Comments {
			b.WriteString(indent)
			b.WriteString("# ")
			b.WriteString(c)
			b.WriteByte('\n')
		}

		if strings.TrimSpace(n.Name) == "" {
			continue
		}

		b.WriteString(indent)
		b.WriteString(n.Name)
		for _, p := range n.Params {
			b.WriteByte(' ')
			b.WriteString(p)
		}

		if n.HasBlock {
			b.WriteString(" {")
			if n.Inline != "" {
				b.WriteString(" # ")
				b.WriteString(n.Inline)
			}
			b.WriteByte('\n')
			renderNodes(b, n.Block, depth+1)
			b.WriteString(indent)
			b.WriteString("}\n")
			// A blank line between top-level blocks; nested ones stay tight.
			if depth == 0 && i < len(nodes)-1 {
				b.WriteByte('\n')
			}
			continue
		}

		b.WriteByte(';')
		if n.Inline != "" {
			b.WriteString(" # ")
			b.WriteString(n.Inline)
		}
		b.WriteByte('\n')
	}
}

func paramAt(params []string, i int) string {
	if i < len(params) {
		return params[i]
	}
	return ""
}

// ---------------------------------------------------------------- summaries

// ServerSummary is the at-a-glance view the file list shows next to each config,
// so an operator can find "the one serving api.example.com" without opening
// every file.
type ServerSummary struct {
	Listen     []string `json:"listen"`
	ServerName []string `json:"server_name"`
	Locations  []string `json:"locations"`
	SSL        bool     `json:"ssl"`
	Root       string   `json:"root,omitempty"`
}

type FileSummary struct {
	Servers   []ServerSummary `json:"servers"`
	Upstreams []string        `json:"upstreams"`
	ParseErr  string          `json:"parse_error,omitempty"`
}

func Summarize(content string) FileSummary {
	res := Parse(content)
	summary := FileSummary{Servers: []ServerSummary{}, Upstreams: []string{}, ParseErr: res.Error}
	walk(res.Nodes, func(n Node) {
		switch n.Name {
		case "upstream":
			summary.Upstreams = append(summary.Upstreams, paramAt(n.Params, 0))
		case "server":
			// An upstream's `server 127.0.0.1:8080;` shares the name but has no
			// block; only block-form servers are virtual hosts.
			if !n.HasBlock {
				return
			}
			summary.Servers = append(summary.Servers, summarizeServer(n))
		}
	})
	return summary
}

func summarizeServer(n Node) ServerSummary {
	s := ServerSummary{Listen: []string{}, ServerName: []string{}, Locations: []string{}}
	for _, child := range n.Block {
		switch child.Name {
		case "listen":
			joined := strings.Join(child.Params, " ")
			s.Listen = append(s.Listen, joined)
			if strings.Contains(joined, "ssl") {
				s.SSL = true
			}
		case "server_name":
			s.ServerName = append(s.ServerName, child.Params...)
		case "location":
			s.Locations = append(s.Locations, strings.Join(child.Params, " "))
		case "root":
			s.Root = paramAt(child.Params, 0)
		case "ssl_certificate":
			s.SSL = true
		}
	}
	return s
}

// walk visits every node depth-first, parents before children.
func walk(nodes []Node, fn func(Node)) {
	for _, n := range nodes {
		fn(n)
		if len(n.Block) > 0 {
			walk(n.Block, fn)
		}
	}
}

// Validate does a cheap structural sanity check before nginx ever sees the text.
// It catches the mistakes the form editor can make (a block directive with no
// name, unbalanced braces from a raw paste) with a clearer message than nginx's
// "unexpected end of file".
func Validate(nodes []Node) error {
	var problem error
	walk(nodes, func(n Node) {
		if problem != nil {
			return
		}
		if strings.TrimSpace(n.Name) == "" && n.Name != rawDirective {
			problem = fmt.Errorf("存在没有名称的指令")
			return
		}
		for _, p := range n.Params {
			if strings.ContainsAny(p, "{};") && n.Name != rawDirective {
				problem = fmt.Errorf("指令 %q 的参数 %q 含有 { } 或 ; ，请改用原文编辑", n.Name, p)
				return
			}
		}
	})
	return problem
}
