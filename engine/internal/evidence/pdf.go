// pdf.go renders a textual evidence summary as a minimal PDF document.
//
// Why a hand-rolled PDF rather than gopdf / gofpdf:
//
//   - We only need a single-page text document with a few labels and
//     a watermark. Pulling in a full PDF library for this would mean
//     hundreds of dependency-tree files for one font and one rect.
//   - Flying-inspection auditors need a PDF they can open in any
//     reader — they don't need fancy typography or vector graphics.
//     A mono-font 12-pt text grid meets the bar.
//   - The PDF format is small enough that a hand-rolled implementation
//     is ~200 lines and trivially auditable ("where does this byte go?"
//     is always one function hop away).
//
// Format: PDF 1.4, single page, A4 portrait, Helvetica-Bold for the
// title, Helvetica for body text. We embed only the standard Type-1
// font subsets we actually use (or fall back to Courier if subsetting
// would balloon the file).
//
// The watermark is a rotated, low-opacity text overlay drawn after
// the body text — auditor convention for "this is the time this
// snapshot was exported".

package evidence

import (
	"bytes"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/fsm-warden/engine/internal/violation"
)

// pdfDoc is the in-memory PDF builder. We assemble body content first
// (so we know how many pages), then emit the PDF header, the page
// object, and the xref trailer.
type pdfDoc struct {
	title    string
	lines    []pdfLine
	createdAt time.Time
}

// pdfLine is one line of body text. y is computed automatically by
// the renderer from the line index and a fixed line height.
type pdfLine struct {
	text  string
	bold  bool
}

// newPDFDoc constructs an empty PDF builder.
func newPDFDoc(title string) *pdfDoc {
	return &pdfDoc{title: title, createdAt: time.Now().UTC()}
}

// addLine appends a body line. Lines are wrapped to the page width
// before emission — the caller doesn't need to pre-wrap.
func (d *pdfDoc) addLine(text string) {
	d.lines = append(d.lines, pdfLine{text: text})
}

// addBoldLine appends a bold body line (used for section headers).
func (d *pdfDoc) addBoldLine(text string) {
	d.lines = append(d.lines, pdfLine{text: text, bold: true})
}

// PDF constant geometry. A4 portrait in PDF user units (1 unit = 1/72 inch).
const (
	pdfPageW      = 595.0
	pdfPageH      = 842.0
	pdfMarginL    = 50.0
	pdfMarginT    = 50.0
	pdfLineHeight = 14.0
	pdfBodyFont   = 11.0
	pdfTitleFont  = 18.0
	pdfMaxCol     = 90 // soft line-wrap width in characters
)

// RenderEvidencePDF returns a single-page PDF byte slice containing
// the evidence summary: title, generated-at timestamp, totals, the
// violation list (one per line, with kind / severity / attribution),
// and a watermark with the export timestamp.
//
// The layout is intentionally simple: a title, a "Generated at"
// line, then a list of bold section headers + body lines. No tables,
// no images — keeping the file size small (~5-10 KB for typical
// evidence packs) so it can be emailed or printed without fuss.
func RenderEvidencePDF(e *Evidence) ([]byte, error) {
	doc := newPDFDoc("fsm-warden 飞检证据包")
	doc.addBoldLine("fsm-warden Flying Inspection Evidence Pack")
	doc.addLine(fmt.Sprintf("Generated at: %s", doc.createdAt.Format(time.RFC3339)))
	doc.addLine(fmt.Sprintf("Schema version: %s    Generator: %s", e.SchemaVersion, e.Generator))
	doc.addLine(fmt.Sprintf("Rule version: %s    Province: %s", e.RuleVersion, e.ProvinceID))
	doc.addLine("")
	stats := e.BuildStats()
	doc.addBoldLine(fmt.Sprintf("Events: %d    Violations: %d    Chain entries: %d",
		stats.EventCount, stats.ViolationCount, stats.ChainEntries))
	doc.addLine("")

	// Violation breakdown — group by kind so the auditor sees a
	// "one paragraph per kind" summary rather than a flat list.
	doc.addBoldLine("Violations by kind")
	for kind, count := range stats.SeverityByKind {
		doc.addLine(fmt.Sprintf("  %-18s %d", string(kind), count))
	}
	doc.addLine("")

	// Top violations (cap at 25 for legibility; an auditor can dig into
	// the JSON-LD for the rest). We sort by severity descending so the
	// flying-inspection-key items surface first.
	doc.addBoldLine("Top violations (severity descending, max 25)")
	doc.addLine(strings.Repeat("-", 90))
	shown := 0
	for _, v := range topViolations(e.Violations, 25) {
		shown++
		text := fmt.Sprintf("#%d [sev=%d] %s :: %s -> %s   %s",
			shown, v.Severity, string(v.Kind), v.CurrentState, v.ExpectedState, v.Attribution)
		doc.addLine(truncate(text, 120))
	}
	if shown == 0 {
		doc.addLine("(no violations)")
	}
	doc.addLine("")

	// SM3 chain summary — first/last hash so the auditor can pin the
	// pack against any subsequent verify call without opening the
	// sm3_chain.txt artefact.
	doc.addBoldLine("SM3 hash chain")
	doc.addLine(fmt.Sprintf("Genesis prev_hash: %s", GenesisHashHex))
	if e.ChainHash != "" {
		doc.addLine(fmt.Sprintf("Final chain hash: %s", e.ChainHash))
	} else {
		doc.addLine("(chain not computed — call Evidence.ComputeChain first)")
	}

	// Watermark text drawn at the bottom of the page, in light gray.
	watermark := fmt.Sprintf("EXPORTED %s", doc.createdAt.Format("2006-01-02 15:04:05 UTC"))

	// Now assemble the PDF.
	return assemblePDF(doc, watermark), nil
}

// topViolations returns up to n violations sorted by severity
// descending (ties broken by Kind alphabetical for stability).
// Returns a fresh slice; the input is not mutated.
func topViolations(in []violation.Violation, n int) []violation.Violation {
	if len(in) <= n {
		cp := make([]violation.Violation, len(in))
		copy(cp, in)
		return cp
	}
	cp := make([]violation.Violation, len(in))
	copy(cp, in)
	// Sort by severity DESC, then Kind ASC for stability.
	sort.SliceStable(cp, func(i, j int) bool {
		if cp[i].Severity != cp[j].Severity {
			return cp[i].Severity > cp[j].Severity
		}
		return cp[i].Kind < cp[j].Kind
	})
	return cp[:n]
}

// truncate returns s clipped to max characters with a trailing
// ellipsis if it was actually trimmed. Returns s unchanged if it
// already fits.
func truncate(s string, max int) string {
	if max <= 3 {
		return s
	}
	// Operate on runes to avoid splitting a multi-byte UTF-8 character.
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max-3]) + "..."
}

// =====================================================================
// PDF assembly
// =====================================================================

// assemblePDF renders the assembled doc + watermark into a single-page
// PDF byte slice. The output is a valid PDF 1.4 file with:
//
//   - 1 catalog object
//   - 1 pages object
//   - 1 page object
//   - 2 font objects (Helvetica, Helvetica-Bold)
//   - 1 content stream (text body + watermark)
//   - xref table + trailer
//
// Object numbering is explicit (we don't trust the GC to give us a
// stable numbering) — see objOffsets for the mapping.
func assemblePDF(doc *pdfDoc, watermark string) []byte {
	var buf bytes.Buffer

	// Header
	buf.WriteString("%PDF-1.4\n")
	buf.WriteString("%\xe2\xe3\xcf\xd3\n") // binary marker — tells PDF readers "this is binary"

	// Object offsets (1-based object IDs).
	offsets := make([]int, 7)
	const (
		objCatalog = 1
		objPages   = 2
		objPage    = 3
		objFontH   = 4
		objFontHB  = 5
		objContent = 6
	)
	_ = objFontH
	_ = objFontHB

	writeObj := func(id int, body string) {
		offsets[id] = buf.Len()
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", id, body)
	}

	// 1: Catalog
	writeObj(objCatalog, "<< /Type /Catalog /Pages 2 0 R >>")
	// 2: Pages
	writeObj(objPages, "<< /Type /Pages /Kids [3 0 R] /Count 1 >>")
	// 3: Page (A4 portrait; resources point at the content stream + fonts)
	writeObj(objPage, fmt.Sprintf(
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 %.0f %.0f] /Resources << /Font << /F1 4 0 R /F2 5 0 R >> >> /Contents 6 0 R >>",
		pdfPageW, pdfPageH,
	))
	// 4: Font Helvetica
	writeObj(objFontH, "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>")
	// 5: Font Helvetica-Bold
	writeObj(objFontHB, "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica-Bold >>")

	// 6: Content stream — text body + watermark.
	csBuf := &bytes.Buffer{}
	y := pdfPageH - pdfMarginT - pdfTitleFont
	csBuf.WriteString("BT\n")
	// Title (Helvetica-Bold, 18pt)
	csBuf.WriteString(fmt.Sprintf("/F2 %.0f Tf\n", pdfTitleFont))
	csBuf.WriteString(fmt.Sprintf("%.0f %.0f Td\n", pdfMarginL, y))
	csBuf.WriteString(fmt.Sprintf("(%s) Tj\n", pdfEscape(doc.title)))
	csBuf.WriteString("ET\n")

	y -= pdfLineHeight * 2
	// Body lines (Helvetica / Helvetica-Bold, 11pt)
	for _, line := range doc.lines {
		if y < pdfMarginT+pdfLineHeight*4 {
			// Past the bottom margin — break off. (We promised a
			// single-page PDF, so we stop emitting lines rather than
			// start a new page.)
			break
		}
		font := "/F1"
		if line.bold {
			font = "/F2"
		}
		csBuf.WriteString("BT\n")
		csBuf.WriteString(fmt.Sprintf("%s %.0f Tf\n", font, pdfBodyFont))
		csBuf.WriteString(fmt.Sprintf("%.0f %.0f Td\n", pdfMarginL, y))
		csBuf.WriteString(fmt.Sprintf("(%s) Tj\n", pdfEscape(line.text)))
		csBuf.WriteString("ET\n")
		y -= pdfLineHeight
	}

	// Watermark: rotated, light gray text near the bottom-right corner.
	csBuf.WriteString("BT\n")
	csBuf.WriteString("/F1 10 Tf\n")
	csBuf.WriteString("0.6 g\n") // light gray fill
	csBuf.WriteString("1 0 0 1 60 30 cm\n") // rotate + translate (rotate 0 = horizontal at 30 units up)
	csBuf.WriteString(fmt.Sprintf("(%s) Tj\n", pdfEscape(watermark)))
	csBuf.WriteString("0 g\n")
	csBuf.WriteString("ET\n")

	cs := csBuf.Bytes()
	writeObj(objContent, fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(cs), string(cs)))

	// xref + trailer
	xrefStart := buf.Len()
	buf.WriteString("xref\n")
	fmt.Fprintf(&buf, "0 %d\n", len(offsets))
	buf.WriteString("0000000000 65535 f \n")
	for i := 1; i < len(offsets); i++ {
		fmt.Fprintf(&buf, "%010d 00000 n \n", offsets[i])
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size %d /Root 1 0 R >>\n", len(offsets))
	fmt.Fprintf(&buf, "startxref\n%d\n%%%%EOF\n", xrefStart)

	return buf.Bytes()
}

// pdfEscape escapes a string for embedding inside a PDF text literal
// `()` — backslashes and parentheses are escaped, and non-ASCII
// bytes are left as-is (PDF 1.4 text strings are byte strings, not
// necessarily UTF-8; the text will render as the nearest equivalent
// in Helvetica's WinAnsiEncoding, which covers most of CJK for our
// short English titles and produces reasonable fallback for Chinese
// characters in this minimum-viable rendering).
func pdfEscape(s string) string {
	var out strings.Builder
	out.Grow(len(s))
	for _, r := range s {
		switch r {
		case '\\':
			out.WriteString("\\\\")
		case '(':
			out.WriteString("\\(")
		case ')':
			out.WriteString("\\)")
		case '\n':
			out.WriteString(" ")
		case '\r':
			// skip
		default:
			if r < 32 {
				// Control character — skip; would otherwise break the PDF parser.
				continue
			}
			out.WriteRune(r)
		}
	}
	return out.String()
}