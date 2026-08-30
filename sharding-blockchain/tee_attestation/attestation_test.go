package tee_attestation

import (
	"bytes"
	"testing"
)

// 构造一个符合 _serializeOutput 布局的 397B 伪输出。
func fakeVerifiedOutput(tcbStatus uint8, reportData []byte) []byte {
	out := make([]byte, serializedOutputLen)
	out[0], out[1] = 0, 3 // quote_version = 3
	// tee_type 默认 0x00000000 (SGX)
	out[offTCBStatus] = tcbStatus
	copy(out[offFMSPC:offISVReport], []byte{0x00, 0x90, 0x6e, 0xa1, 0x00, 0x00})
	for i := 0; i < 32; i++ {
		out[offMrEnclave+i] = byte(i)
		out[offMrSigner+i] = byte(0xa0 + i)
	}
	copy(out[offReportData:offReportData+reportDataLen], reportData)
	return out
}

func TestParseVerifiedOutput(t *testing.T) {
	rd := ReportDataForPublicKey("test-pk")
	raw := fakeVerifiedOutput(TCBStatusOK, rd[:])
	vo, err := ParseVerifiedOutput(raw)
	if err != nil {
		t.Fatalf("ParseVerifiedOutput: %v", err)
	}
	if vo.QuoteVersion != 3 {
		t.Fatalf("quote version = %d, want 3", vo.QuoteVersion)
	}
	if vo.TCBStatus != TCBStatusOK {
		t.Fatalf("tcb status = %d, want 0", vo.TCBStatus)
	}
	if !bytes.Equal(vo.ReportData[:], rd[:]) {
		t.Fatal("report data mismatch")
	}
	for i := 0; i < 32; i++ {
		if vo.MrEnclave[i] != byte(i) || vo.MrSigner[i] != byte(0xa0+i) {
			t.Fatal("mrEnclave/mrSigner offset wrong")
		}
	}
}

func TestParseVerifiedOutputBadLength(t *testing.T) {
	if _, err := ParseVerifiedOutput(make([]byte, 100)); err == nil {
		t.Fatal("expect error on short output")
	}
}

func TestReportDataBinding(t *testing.T) {
	rd := ReportDataForPublicKey("pk-A")
	h := rd[:32]
	if bytes.Equal(h, make([]byte, 32)) {
		t.Fatal("report data hash empty")
	}
	if !bytes.Equal(rd[32:], make([]byte, 32)) {
		t.Fatal("report data tail must be zero padding")
	}
	if ReportDataForPublicKey("pk-A") != ReportDataForPublicKey("pk-A") ||
		ReportDataForPublicKey("pk-A") == ReportDataForPublicKey("pk-B") {
		t.Fatal("report data binding not deterministic / not key-dependent")
	}
}

func TestTCBStatusAcceptable(t *testing.T) {
	for _, s := range []uint8{TCBStatusOK, TCBStatusSWHardeningNeeded, TCBStatusConfigurationNeeded,
		TCBStatusConfigurationAndSWHardeningNeeded} {
		if !tcbStatusAcceptable(s) {
			t.Fatalf("status %d should be acceptable", s)
		}
	}
	for _, s := range []uint8{TCBStatusOutOfDate, TCBStatusOutOfDateConfigurationNeeded,
		TCBStatusRevoked, TCBStatusUnrecognized} {
		if tcbStatusAcceptable(s) {
			t.Fatalf("status %d should be rejected", s)
		}
	}
}
