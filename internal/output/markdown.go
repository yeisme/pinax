package output

import (
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	extast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"
)

var markdownParser = sync.OnceValue(func() goldmark.Markdown {
	return goldmark.New(goldmark.WithExtensions(extension.GFM))
})

func renderMarkdownBody(w io.Writer, body string, opts RenderOptions) error {
	body = strings.TrimRight(body, "\n")
	if strings.TrimSpace(body) == "" {
		return nil
	}
	if !opts.Markdown.Enabled {
		_, err := fmt.Fprintln(w, body)
		return err
	}
	style := markdownStyle(opts)
	width := opts.Width
	if width <= 0 {
		width = 100
	}
	rendered := renderMarkdownANSI(body, style, width)
	_, err := fmt.Fprintln(w, strings.TrimRight(rendered, "\n"))
	return err
}

func markdownStyle(opts RenderOptions) string {
	style := strings.ToLower(strings.TrimSpace(opts.Markdown.Style))
	switch style {
	case "ascii", "dark", "light", "notty":
		return style
	case "auto", "":
		if summaryColorEnabledWithOptions(io.Discard, opts) {
			return "dark"
		}
		return "ascii"
	default:
		return "ascii"
	}
}

type mdTermTheme struct {
	styled bool
	h1     lipgloss.Style
	h2     lipgloss.Style
	bold   lipgloss.Style
	italic lipgloss.Style
	code   lipgloss.Style
	link   lipgloss.Style
	quote  lipgloss.Style
}

func newMDTermTheme(style string) mdTermTheme {
	if style == "ascii" || style == "notty" {
		return mdTermTheme{}
	}
	r := lipgloss.NewRenderer(io.Discard)
	r.SetColorProfile(termenv.TrueColor)
	accent := "39"
	codeFG := "222"
	quoteFG := "244"
	if style == "light" {
		accent = "27"
		codeFG = "130"
		quoteFG = "240"
	}
	return mdTermTheme{
		styled: true,
		h1:     r.NewStyle().Bold(true).Foreground(lipgloss.Color(accent)),
		h2:     r.NewStyle().Bold(true),
		bold:   r.NewStyle().Bold(true),
		italic: r.NewStyle().Italic(true),
		code:   r.NewStyle().Foreground(lipgloss.Color(codeFG)),
		link:   r.NewStyle().Foreground(lipgloss.Color(accent)).Underline(true),
		quote:  r.NewStyle().Foreground(lipgloss.Color(quoteFG)),
	}
}

func renderMarkdownANSI(body, style string, width int) string {
	src := []byte(body)
	doc := markdownParser().Parser().Parse(text.NewReader(src))
	theme := newMDTermTheme(style)
	var out strings.Builder
	renderMDBlockChildren(&out, doc, src, theme, width, 0)
	return out.String()
}

func renderMDBlockChildren(out *strings.Builder, parent ast.Node, src []byte, theme mdTermTheme, width, indent int) {
	pad := strings.Repeat("  ", indent)
	first := true
	for child := parent.FirstChild(); child != nil; child = child.NextSibling() {
		if !first && out.Len() > 0 && !strings.HasSuffix(out.String(), "\n\n") {
			out.WriteByte('\n')
		}
		first = false
		switch n := child.(type) {
		case *ast.Heading:
			inline := strings.Repeat("#", max(1, n.Level)) + " " + renderMDInline(n, src, theme)
			if theme.styled {
				if n.Level <= 1 {
					inline = theme.h1.Render(inline)
				} else {
					inline = theme.h2.Render(inline)
				}
			}
			out.WriteString(pad)
			out.WriteString(inline)
			out.WriteByte('\n')
		case *ast.Paragraph, *ast.TextBlock:
			inline := renderMDInline(n, src, theme)
			wrapped := wrapMDText(inline, width-len(pad))
			for _, line := range strings.Split(wrapped, "\n") {
				out.WriteString(pad)
				out.WriteString(line)
				out.WriteByte('\n')
			}
		case *ast.Blockquote:
			var inner strings.Builder
			renderMDBlockChildren(&inner, n, src, theme, max(20, width-2), 0)
			for _, line := range strings.Split(strings.TrimRight(inner.String(), "\n"), "\n") {
				prefix := "│ "
				if theme.styled {
					prefix = theme.quote.Render("│ ")
				}
				out.WriteString(pad)
				out.WriteString(prefix)
				out.WriteString(line)
				out.WriteByte('\n')
			}
		case *ast.FencedCodeBlock, *ast.CodeBlock:
			lines := n.Lines()
			for i := 0; i < lines.Len(); i++ {
				seg := lines.At(i)
				line := strings.TrimRight(string(seg.Value(src)), "\n")
				if theme.styled {
					line = theme.code.Render(line)
				}
				out.WriteString(pad)
				out.WriteString("  ")
				out.WriteString(line)
				out.WriteByte('\n')
			}
		case *ast.List:
			idx := n.Start
			if idx == 0 {
				idx = 1
			}
			for li := n.FirstChild(); li != nil; li = li.NextSibling() {
				marker := "• "
				if n.IsOrdered() {
					marker = fmt.Sprintf("%d. ", idx)
					idx++
				}
				var itemBuf strings.Builder
				renderMDBlockChildren(&itemBuf, li, src, theme, max(20, width-len(pad)-len(marker)), indent+1)
				itemLines := strings.Split(strings.TrimRight(itemBuf.String(), "\n"), "\n")
				for j, line := range itemLines {
					trimmed := strings.TrimPrefix(line, strings.Repeat("  ", indent+1))
					if j == 0 {
						out.WriteString(pad)
						out.WriteString(marker)
						out.WriteString(trimmed)
					} else {
						out.WriteString(pad)
						out.WriteString(strings.Repeat(" ", len(marker)))
						out.WriteString(trimmed)
					}
					out.WriteByte('\n')
				}
			}
		case *ast.ThematicBreak:
			out.WriteString(pad)
			out.WriteString(strings.Repeat("─", minInt(width, 40)))
			out.WriteByte('\n')
		default:
			if child.HasChildren() {
				renderMDBlockChildren(out, child, src, theme, width, indent)
			}
		}
	}
}

func renderMDInline(node ast.Node, src []byte, theme mdTermTheme) string {
	var b strings.Builder
	for child := node.FirstChild(); child != nil; child = child.NextSibling() {
		switch n := child.(type) {
		case *ast.Text:
			b.Write(n.Segment.Value(src))
			if n.SoftLineBreak() {
				b.WriteByte(' ')
			} else if n.HardLineBreak() {
				b.WriteByte('\n')
			}
		case *ast.String:
			b.Write(n.Value)
		case *ast.CodeSpan:
			txt := renderMDInline(n, src, theme)
			if theme.styled {
				txt = theme.code.Render(txt)
			}
			b.WriteString(txt)
		case *ast.Emphasis:
			txt := renderMDInline(n, src, theme)
			if theme.styled {
				if n.Level >= 2 {
					txt = theme.bold.Render(txt)
				} else {
					txt = theme.italic.Render(txt)
				}
			}
			b.WriteString(txt)
		case *ast.Link:
			label := renderMDInline(n, src, theme)
			dest := string(n.Destination)
			if theme.styled {
				label = theme.link.Render(label)
			}
			if dest != "" && dest != label {
				b.WriteString(label + " (" + dest + ")")
			} else {
				b.WriteString(label)
			}
		case *extast.TaskCheckBox:
			if n.IsChecked {
				b.WriteString("[x] ")
			} else {
				b.WriteString("[ ] ")
			}
		default:
			if child.HasChildren() {
				b.WriteString(renderMDInline(child, src, theme))
			} else if raw, ok := child.(*ast.RawHTML); ok {
				for i := 0; i < raw.Segments.Len(); i++ {
					seg := raw.Segments.At(i)
					b.Write(seg.Value(src))
				}
			}
		}
	}
	return b.String()
}

func wrapMDText(text string, width int) string {
	if width <= 0 || ansi.StringWidth(text) <= width {
		return text
	}
	return ansi.Wordwrap(text, width, "")
}
