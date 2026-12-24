package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// buildSyntheticPDF generates a valid minimal multi-page PDF in memory with
// optional padding bytes in a comment stream so tests can verify large (>1 MiB)
// uncapped PDF handling without external fixtures.
func buildSyntheticPDF(pages []string, extraPaddingBytes int) []byte {
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	if extraPaddingBytes > 0 {
		buf.WriteString("%")
		buf.Write(bytes.Repeat([]byte("A"), extraPaddingBytes))
		buf.WriteString("\n")
	}

	offsets := []int{0}
	writeObj := func(num int, body string) {
		offsets = append(offsets, buf.Len())
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", num, body)
	}

	// 1: Catalog, 2: Pages, 3: Font, then pairs of (Page, Content) starting at 4.
	kids := make([]string, len(pages))
	for i := range pages {
		kids[i] = fmt.Sprintf("%d 0 R", 4+i*2)
	}
	writeObj(1, "<< /Type /Catalog /Pages 2 0 R >>")
	writeObj(2, fmt.Sprintf("<< /Type /Pages /Kids [ %s ] /Count %d >>", strings.Join(kids, " "), len(pages)))
	writeObj(3, "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>")

	for i, text := range pages {
		pageNum := 4 + i*2
		contentNum := pageNum + 1
		writeObj(pageNum, fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 3 0 R >> >> /Contents %d 0 R >>", contentNum))

		var stream bytes.Buffer
		if strings.TrimSpace(text) != "" {
			stream.WriteString("BT /F1 12 Tf 72 720 Td\n")
			for lineIdx, line := range strings.Split(text, "\n") {
				esc := strings.NewReplacer(`\`, `\\`, `(`, `\(`, `)`, `\)`).Replace(line)
				if lineIdx > 0 {
					stream.WriteString("0 -16 Td ")
				}
				fmt.Fprintf(&stream, "(%s) Tj\n", esc)
			}
			stream.WriteString("ET\n")
		}
		writeObj(contentNum, fmt.Sprintf("<< /Length %d >>\nstream\n%sendstream", stream.Len(), stream.String()))
	}

	xrefPos := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n", len(offsets))
	buf.WriteString("0000000000 65535 f \n")
	for _, off := range offsets[1:] {
		fmt.Fprintf(&buf, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offsets), xrefPos)
	return buf.Bytes()
}

func TestAgentPDFGrepAndPageReadUncappedSize(t *testing.T) {
	repo := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(repo, "docs"), 0755))

	// Create a >1.2 MiB multi-page PDF (including an empty/scanned page 2) to prove
	// PDFs are not restricted by the 1 MiB text file cap.
	pdfBytes := buildSyntheticPDF([]string{
		"Supplier Onboarding Policy\nAll suppliers require KYB verification.",
		"", // simulates scanned/image-only page with no text
		"Payout Approval Rules\nTransfers over 10000 USD require finance_signoff before release.",
		"Exception Escalation\nEscalate blocked payouts to compliance_review within 24h.",
	}, 1_250_000)
	require.Greater(t, len(pdfBytes), maxRepoFileSize)
	pdfPath := filepath.Join(repo, "docs", "supplier-policy.pdf")
	require.NoError(t, os.WriteFile(pdfPath, pdfBytes, 0644))

	var out, errOut bytes.Buffer
	sb, err := newRepoSandbox(repo, defaultRulebooksDir, nil, nil, &out, &errOut, true, false)
	require.NoError(t, err)

	// 1. repo_list_files discovers the large PDF.
	listRes := sb.execute(context.Background(), "repo_list_files", map[string]any{})
	require.Equal(t, true, listRes["ok"])
	require.Contains(t, listRes["files"], "docs/supplier-policy.pdf")

	// 2. repo_search greps directly into PDF contents and returns exact 1-based page numbers.
	searchRes := sb.execute(context.Background(), "repo_search", map[string]any{
		"query": "finance_signoff",
	})
	require.Equal(t, true, searchRes["ok"])
	rawMatches := searchRes["matches"]
	require.NotNil(t, rawMatches)
	searchJSON, err := encodeJSONString(searchRes)
	require.NoError(t, err)
	require.Contains(t, searchJSON, `"path":"docs/supplier-policy.pdf"`)
	require.Contains(t, searchJSON, `"page":3`)
	require.Contains(t, searchJSON, "finance_signoff")

	// Regex grep scoped directly to the single PDF file also works.
	regexRes := sb.execute(context.Background(), "repo_search", map[string]any{
		"path":  "docs/supplier-policy.pdf",
		"query": "compliance_\\w+",
		"regex": true,
	})
	require.Equal(t, true, regexRes["ok"])
	regexJSON, err := encodeJSONString(regexRes)
	require.NoError(t, err)
	require.Contains(t, regexJSON, `"page":4`)
	require.Contains(t, regexJSON, "compliance_review")

	// 3. read_pdf reads only the requested page range and reports scanned/empty page warnings.
	readRes := sb.execute(context.Background(), "read_pdf", map[string]any{
		"path":       "docs/supplier-policy.pdf",
		"start_page": 2,
		"end_page":   3,
	})
	require.Equal(t, true, readRes["ok"])
	require.Equal(t, 4, readRes["total_pages"])
	require.Equal(t, 2, readRes["start_page"])
	require.Equal(t, 3, readRes["end_page"])
	require.Equal(t, true, readRes["truncated"])
	require.Contains(t, readRes["content"], "--- Page 3 ---")
	require.Contains(t, readRes["content"], "finance_signoff")
	require.NotContains(t, readRes["content"], "KYB verification")
	warnings, _ := readRes["warnings"].([]string)
	require.NotEmpty(t, warnings)
	require.Contains(t, warnings[0], "Page 2")

	// 4. repo_read_file on a PDF returns a helpful hint pointing to read_pdf / repo_search.
	wrongTool := sb.execute(context.Background(), "repo_read_file", map[string]any{"path": "docs/supplier-policy.pdf"})
	require.Equal(t, false, wrongTool["ok"])
	require.Contains(t, wrongTool["error"], "read_pdf")

	// 5. read_pdf rejects non-PDF files.
	require.NoError(t, os.WriteFile(filepath.Join(repo, "docs", "notes.md"), []byte("# Notes\n"), 0644))
	nonPDF := sb.execute(context.Background(), "read_pdf", map[string]any{"path": "docs/notes.md"})
	require.Equal(t, false, nonPDF["ok"])
	require.Contains(t, nonPDF["error"], "not a PDF")
}

func TestAgentBPMNAndMermaidSupport(t *testing.T) {
	repo := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(repo, "flows"), 0755))

	bpmnXML := `<?xml version="1.0" encoding="UTF-8"?>
<bpmn:definitions xmlns:bpmn="http://www.omg.org/spec/BPMN/20100524/MODEL"
                  xmlns:bpmndi="http://www.omg.org/spec/BPMN/20100524/DI"
                  xmlns:dc="http://www.omg.org/spec/DD/20100524/DC">
  <bpmn:process id="refund_process" isExecutable="true">
    <bpmn:startEvent id="start_1" name="Refund Requested" />
    <bpmn:userTask id="task_review" name="Finance Approval" />
    <bpmn:exclusiveGateway id="gw_amount" name="Amount > 5000?" />
    <bpmn:sequenceFlow id="flow_1" sourceRef="start_1" targetRef="gw_amount" />
    <bpmn:sequenceFlow id="flow_high" sourceRef="gw_amount" targetRef="task_review">
      <bpmn:conditionExpression>amount &gt; 5000</bpmn:conditionExpression>
    </bpmn:sequenceFlow>
  </bpmn:process>
  <bpmndi:BPMNDiagram id="diagram_1">
    <bpmndi:BPMNPlane id="plane_1" bpmnElement="refund_process">
      <bpmndi:BPMNShape id="shape_1" bpmnElement="start_1">
        <dc:Bounds x="100" y="200" width="36" height="36" />
        <dc:Note>DIAGRAM_NOISE_COORDINATE_TOKEN</dc:Note>
      </bpmndi:BPMNShape>
    </bpmndi:BPMNPlane>
  </bpmndi:BPMNDiagram>
</bpmn:definitions>`
	require.NoError(t, os.WriteFile(filepath.Join(repo, "flows", "refund.bpmn"), []byte(bpmnXML), 0644))

	mermaidSrc := `flowchart TD
    A[Order Submitted] --> B{Fraud Score > 80?}
    B -->|Yes| C[Manual Compliance Review]
    B -->|No| D[Auto Capture Payment]
`
	require.NoError(t, os.WriteFile(filepath.Join(repo, "flows", "checkout.mmd"), []byte(mermaidSrc), 0644))

	var out, errOut bytes.Buffer
	sb, err := newRepoSandbox(repo, defaultRulebooksDir, nil, nil, &out, &errOut, true, false)
	require.NoError(t, err)

	// repo_read_file strips <bpmndi:BPMNDiagram> while keeping process semantics.
	readBPMN := sb.execute(context.Background(), "repo_read_file", map[string]any{"path": "flows/refund.bpmn"})
	require.Equal(t, true, readBPMN["ok"])
	require.Equal(t, true, readBPMN["diagram_stripped"])
	require.Contains(t, readBPMN["content"], "Finance Approval")
	require.Contains(t, readBPMN["content"], "amount &gt; 5000")
	require.NotContains(t, readBPMN["content"], "DIAGRAM_NOISE_COORDINATE_TOKEN")
	require.NotContains(t, readBPMN["content"], "BPMNDiagram")

	// repo_search on BPMN finds process tasks and skips stripped diagram noise.
	hitBPMN := sb.execute(context.Background(), "repo_search", map[string]any{"query": "Finance Approval"})
	require.Equal(t, true, hitBPMN["ok"])
	hitJSON, _ := encodeJSONString(hitBPMN)
	require.Contains(t, hitJSON, "flows/refund.bpmn")

	missNoise := sb.execute(context.Background(), "repo_search", map[string]any{"query": "DIAGRAM_NOISE_COORDINATE_TOKEN"})
	require.Equal(t, true, missNoise["ok"])
	missJSON, _ := encodeJSONString(missNoise)
	require.NotContains(t, missJSON, "DIAGRAM_NOISE_COORDINATE_TOKEN")

	// Mermaid files work natively in repo_list_files, repo_search, and repo_read_file.
	readMermaid := sb.execute(context.Background(), "repo_read_file", map[string]any{"path": "flows/checkout.mmd"})
	require.Equal(t, true, readMermaid["ok"])
	require.Contains(t, readMermaid["content"], "Manual Compliance Review")
	searchMermaid := sb.execute(context.Background(), "repo_search", map[string]any{"query": "Fraud Score"})
	require.Equal(t, true, searchMermaid["ok"])
	mermaidJSON, _ := encodeJSONString(searchMermaid)
	require.Contains(t, mermaidJSON, "flows/checkout.mmd")
}

func TestAgentMountedDocsFlagAndSecurity(t *testing.T) {
	repo := t.TempDir()
	extDir := t.TempDir()
	pdfFile := filepath.Join(extDir, "handbook.pdf")
	require.NoError(t, os.WriteFile(pdfFile, buildSyntheticPDF([]string{"External Policy\nRequire kyc_passed before payout."}, 0), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(extDir, ".env"), []byte("SECRET=1\n"), 0600))

	var out, errOut bytes.Buffer
	sb, err := newRepoSandbox(repo, defaultRulebooksDir, nil, nil, &out, &errOut, true, false)
	require.NoError(t, err)
	require.NoError(t, sb.mountDocs([]string{pdfFile}))

	// Listed under @docs/<slug>/<filename>.
	listed := sb.execute(context.Background(), "repo_list_files", map[string]any{"path": "@docs"})
	require.Equal(t, true, listed["ok"])
	require.Equal(t, []string{"@docs/handbook/handbook.pdf"}, listed["files"])

	// Greppable and readable via read_pdf.
	searched := sb.execute(context.Background(), "repo_search", map[string]any{"query": "kyc_passed"})
	require.Equal(t, true, searched["ok"])
	sJSON, _ := encodeJSONString(searched)
	require.Contains(t, sJSON, "@docs/handbook/handbook.pdf")

	read := sb.execute(context.Background(), "read_pdf", map[string]any{"path": "@docs/handbook/handbook.pdf"})
	require.Equal(t, true, read["ok"])
	require.Contains(t, read["content"], "kyc_passed")

	// propose_rulebook rejects writing to @docs/...
	prop := sb.execute(context.Background(), "propose_rulebook", map[string]any{
		"name":   "bad",
		"path":   "@docs/handbook/bad.rulebook.ts",
		"source": `import { rulebook } from "@threadify/rules"; export default rulebook("bad", []);`,
	})
	require.Equal(t, false, prop["ok"])
	require.Contains(t, prop["error"], "read-only")

	// Mounting sensitive files or filesystem root is rejected.
	_, err = resolveMountedDocs([]string{filepath.Join(extDir, ".env")})
	require.Error(t, err)
	_, err = resolveMountedDocs([]string{"/"})
	require.Error(t, err)
}

func encodeJSONString(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func TestAgentPDFAndBPMNConcurrentRace(t *testing.T) {
	dir := t.TempDir()
	pdfPath := filepath.Join(dir, "concurrent.pdf")
	require.NoError(t, os.WriteFile(pdfPath, buildSyntheticPDF([]string{
		"Page one onboarding policy with customer_id",
		"Page two payout approval rule with finance_signoff",
		"Page three escalation policy",
	}, 0), 0644))
	bpmnData := []byte(`<?xml version="1.0"?><bpmn:definitions xmlns:bpmn="http://www.omg.org/spec/BPMN/20100524/MODEL" xmlns:bpmndi="http://www.omg.org/spec/BPMN/20100524/DI"><bpmn:process id="p1"><bpmn:task id="t1" name="Approve" /></bpmn:process><bpmndi:BPMNDiagram><bpmndi:BPMNPlane/></bpmndi:BPMNDiagram></bpmn:definitions>`)

	errCh := make(chan error, 16)
	for i := 0; i < 8; i++ {
		go func() {
			res, err := readPDFPages(pdfPath, 1, 3, maxPDFReadPages, maxReadBytes)
			if err != nil {
				errCh <- err
				return
			}
			if res.TotalPages != 3 || !strings.Contains(res.Content, "finance_signoff") {
				errCh <- fmt.Errorf("unexpected pdf read result: %+v", res)
				return
			}
			errCh <- nil
		}()
		go func() {
			matches, _, _, err := searchPDFFile(pdfPath, "concurrent.pdf", "finance_signoff", nil, 10, maxReadBytes)
			if err != nil {
				errCh <- err
				return
			}
			if len(matches) != 1 || matches[0].Page != 2 {
				errCh <- fmt.Errorf("unexpected pdf search matches: %+v", matches)
				return
			}
			text, stripped := stripBPMNDiagram(bpmnData)
			if !stripped || !strings.Contains(text, "Approve") || strings.Contains(text, "BPMNDiagram") {
				errCh <- fmt.Errorf("unexpected bpmn strip result: stripped=%v text=%q", stripped, text)
				return
			}
			errCh <- nil
		}()
	}
	for i := 0; i < 16; i++ {
		require.NoError(t, <-errCh)
	}
}

func TestSingleFileDocMountMatchesBasenameAndSlug(t *testing.T) {
	dir := t.TempDir()
	docPath := filepath.Join(dir, "docs", "workflow-spec.md")
	require.NoError(t, os.MkdirAll(filepath.Dir(docPath), 0o755))
	require.NoError(t, os.WriteFile(docPath, []byte("# Spec\nCap is 10000\n"), 0o644))

	sb, err := newRepoSandbox(dir, "", nil, nil, io.Discard, io.Discard, false, false)
	require.NoError(t, err)
	require.NoError(t, sb.mountDocs([]string{docPath}))

	byCanonical := sb.execute(context.Background(), "repo_read_file", map[string]any{"path": "@docs/workflow-spec/workflow-spec.md"})
	require.Equal(t, true, byCanonical["ok"], "canonical lookup failed: %+v", byCanonical)
	require.Contains(t, byCanonical["content"], "Cap is 10000")

	byFilename := sb.execute(context.Background(), "repo_read_file", map[string]any{"path": "@docs/workflow-spec.md"})
	require.Equal(t, true, byFilename["ok"], "filename lookup failed: %+v", byFilename)
	require.Contains(t, byFilename["content"], "Cap is 10000")
}

func TestDotHarnestSDKIsReadOnlyWhileCacheRemainsBlocked(t *testing.T) {
	dir := t.TempDir()
	sdkFile := filepath.Join(dir, ".harnest", "sdk", "go", "unit", "ctx.go")
	cacheFile := filepath.Join(dir, ".harnest", "cache", "state.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(sdkFile), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Dir(cacheFile), 0o755))
	require.NoError(t, os.WriteFile(sdkFile, []byte("package unit\ntype Ctx struct{}\n"), 0o644))
	require.NoError(t, os.WriteFile(cacheFile, []byte(`{"secret":true}`), 0o644))

	sb, err := newRepoSandbox(dir, "", nil, nil, io.Discard, io.Discard, false, false)
	require.NoError(t, err)

	// Root list_files must NOT dump .harnest internals.
	rootList := sb.execute(context.Background(), "repo_list_files", map[string]any{})
	require.Equal(t, true, rootList["ok"])
	require.Empty(t, rootList["files"])

	// Explicit read/list/search under .harnest/sdk works.
	sdkList := sb.execute(context.Background(), "repo_list_files", map[string]any{"path": ".harnest/sdk/go"})
	require.Equal(t, true, sdkList["ok"], "sdk list failed: %+v", sdkList)
	require.Contains(t, sdkList["files"], ".harnest/sdk/go/unit/ctx.go")

	sdkRead := sb.execute(context.Background(), "repo_read_file", map[string]any{"path": ".harnest/sdk/go/unit/ctx.go"})
	require.Equal(t, true, sdkRead["ok"], "sdk read failed: %+v", sdkRead)
	require.Contains(t, sdkRead["content"], "type Ctx struct")

	sdkSearch := sb.execute(context.Background(), "repo_search", map[string]any{"path": ".harnest/sdk/go", "query": "type Ctx"})
	require.Equal(t, true, sdkSearch["ok"], "sdk search failed: %+v", sdkSearch)
	require.NotEmpty(t, sdkSearch["matches"])

	// Other .harnest paths stay blocked with a helpful hint pointing to .harnest/sdk.
	blocked := sb.execute(context.Background(), "repo_read_file", map[string]any{"path": ".harnest/cache/state.json"})
	require.Equal(t, false, blocked["ok"])
	require.Contains(t, blocked["error"], ".harnest/sdk")

	// Writes to .harnest/sdk remain strictly forbidden.
	require.True(t, isRestrictedWritePath(".harnest/sdk/go/unit/ctx.go", false))
}
