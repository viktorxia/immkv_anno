package meta

import (
	"bufio"
	"strings"
	"testing"
)

const (
	fileFormat = "##fileformat=VCFv4.3\n"
	chromLine  = "#CHROM\tPOS\tID\tREF\tALT\tQUAL\tFILTER\tINFO"
)

// TestReadHeader 检查引号里的文字能原样保留，读完表头后还能继续读取数据行。
func TestReadHeader(t *testing.T) {
	const declaration = `##INFO=<Description="a,ID=foo \"quotes\" \\ end",ID="AF",Number=A,Type=Float,Source="test">`
	r := bufio.NewReaderSize(strings.NewReader("##fileformat=VCFv4.1\r\n"+declaration+"\r\n"+chromLine+"\tFORMAT\tsample\r\nfirst data line\n"), 16)
	h, err := ReadHeader(r)
	if err != nil {
		t.Fatal(err)
	}
	const want = `##INFO=<Description="a,ID=foo \"quotes\" \\ end",ID="derived.AF",Number=A,Type=Float,Source="test">`
	if d := h.Info["AF"]; d.Type != "Float" || d.Number != "A" || d.WithID("derived.AF") != want {
		t.Fatalf("incorrect declaration: %+v", d)
	}
	if line, err := r.ReadString('\n'); line != "first data line\n" || err != nil {
		t.Fatalf("data after header: %q, %v", line, err)
	}
	if _, err := ReadHeader(bufio.NewReader(strings.NewReader(fileFormat + chromLine))); err != nil {
		t.Fatalf("header without terminal newline: %v", err)
	}
}

// TestRejectMalformedHeader 检查缺少表头、字段名重复或引号没有闭合时会报错。
func TestRejectMalformedHeader(t *testing.T) {
	const valid = `##INFO=<ID=AF,Number=A,Type=Float,Description="">` + "\n"
	for _, tc := range []struct{ input, want string }{
		{chromLine, "fileformat"},
		{"##fileformat=VCFv4.4\n" + chromLine, "fileformat"},
		{fileFormat, "missing #CHROM"},
		{fileFormat + "#CHROM\tPOS", "invalid #CHROM"},
		{fileFormat + valid + valid + chromLine, `duplicate ##INFO ID "AF"`},
		{fileFormat + `##INFO=<ID=AF,ID=AN,Number=A,Type=Float,Description="">` + "\n" + chromLine, `duplicate ##INFO attribute "ID"`},
		{fileFormat + `##INFO=<ID=AF,Number=A,Type=Float,Description="unclosed>` + "\n" + chromLine, "unclosed quote"},
		{fileFormat + `##INFO=<ID=AF,Number=A,Description="">` + "\n" + chromLine, "requires ID, Type, Number and Description"},
		{fileFormat + `##INFO=<ID=AF,Number=A,Type=Float>` + "\n" + chromLine, "requires ID, Type, Number and Description"},
	} {
		if _, err := ReadHeader(bufio.NewReader(strings.NewReader(tc.input))); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q: got %v, want %q", tc.input, err, tc.want)
		}
	}
}
