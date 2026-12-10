package web

import (
	"bytes"
	"html/template"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/usage"
)

// md renders the usage texts and inbox messages (#72). Their Markdown is
// written by ClaimTemplate and ManagementCluster authors and filled with
// order parameters, so it is not trusted: raw HTML is shown as text
// (escapedHTML; a placeholder such as <name> outside backticks stays
// readable) and links with a dangerous scheme (javascript:, vbscript:,
// file:, data: other than images) are dropped (goldmark's default, no
// html.WithUnsafe). Links leave
// the page in a new tab; they may be absolute, only the UI's own URLs must
// be relative.
var md = goldmark.New(
	goldmark.WithExtensions(extension.GFM),
	goldmark.WithParserOptions(parser.WithASTTransformers(
		util.Prioritized(newTabLinks{}, 100),
	)),
	goldmark.WithRendererOptions(renderer.WithNodeRenderers(
		util.Prioritized(escapedHTML{}, 100),
	)),
)

// markdown is the HTML of Markdown text s; text it cannot render stays
// as preformatted text.
func markdown(s string) template.HTML {
	var b bytes.Buffer
	if err := md.Convert([]byte(s), &b); err != nil {
		return template.HTML("<pre>" + template.HTMLEscapeString(s) + "</pre>") //nolint:gosec // escaped
	}
	return template.HTML(b.String()) //nolint:gosec // goldmark without raw HTML or dangerous links
}

// escapedHTML renders inline and block HTML as the text it is.
type escapedHTML struct{}

func (escapedHTML) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(ast.KindRawHTML, func(w util.BufWriter, src []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
		if entering {
			segs := n.(*ast.RawHTML).Segments
			for i := 0; i < segs.Len(); i++ {
				seg := segs.At(i)
				_, _ = w.WriteString(template.HTMLEscapeString(string(seg.Value(src))))
			}
		}
		return ast.WalkSkipChildren, nil
	})
	reg.Register(ast.KindHTMLBlock, func(w util.BufWriter, src []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		b := n.(*ast.HTMLBlock)
		_, _ = w.WriteString("<p>")
		lines := b.Lines()
		for i := 0; i < lines.Len(); i++ {
			seg := lines.At(i)
			_, _ = w.WriteString(template.HTMLEscapeString(string(seg.Value(src))))
		}
		if b.HasClosure() {
			_, _ = w.WriteString(template.HTMLEscapeString(string(b.ClosureLine.Value(src))))
		}
		_, _ = w.WriteString("</p>\n")
		return ast.WalkSkipChildren, nil
	})
}

// newTabLinks opens every link in a new tab, without an opener.
type newTabLinks struct{}

func (newTabLinks) Transform(doc *ast.Document, _ text.Reader, _ parser.Context) {
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch n.(type) {
		case *ast.Link, *ast.AutoLink:
			n.SetAttributeString("target", []byte("_blank"))
			n.SetAttributeString("rel", []byte("noopener noreferrer"))
		}
		return ast.WalkContinue, nil
	})
}

// usageView is how the order page shows status.usage: the template part
// first and open, the cluster part folded unless there is no template part
// (an order from before claim-machinery-api v0.50.0 or a template without
// spec.usage: the box would be nearly empty), the runtime part left out
// (the order card above shows the XR, its live status and info already),
// the platform parts (#81) folded at the end.
// Text is the fallback for a status written before the parts existed.
type usageView struct {
	Template []usage.Part
	Cluster  []usage.Part
	// Platform are the platform-facing parts (#81), folded below the
	// others; only callers who see them have them (api.ForAudience).
	Platform    []usage.Part
	ClusterOpen bool
	Text        string
	Error       string
}

func viewUsage(u *v1alpha1.UsageStatus) *usageView {
	if u == nil {
		return nil
	}
	v := &usageView{Error: u.Error}
	if len(u.Parts) == 0 {
		v.Text = u.Text
		return v
	}
	for _, p := range u.Parts {
		part := usage.Part{Kind: p.Kind, Audience: p.Audience, Title: p.Title, Text: p.Text}
		if usage.Platform(p.Audience) {
			v.Platform = append(v.Platform, part)
			continue
		}
		switch p.Kind {
		case usage.KindTemplate:
			v.Template = append(v.Template, part)
		case usage.KindCluster:
			v.Cluster = append(v.Cluster, part)
		}
	}
	v.ClusterOpen = len(v.Template) == 0
	return v
}
