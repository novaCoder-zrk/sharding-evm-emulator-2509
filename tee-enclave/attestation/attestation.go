// Package attestation 生成 enclave 的远程证明 ρ（Intel SGX DCAP v3 quote），
// 供注册流程（RegisterEnclave）上链，由链上 AutomataDcapV3Attestation 合约验证。
//
// 真实环境中 quote 由 DCAP Quote Generation Library（或 Nitro NSM 等）在
// enclave 内产出；本仿真项目通过 Provider 抽象支持两种来源：
//   - "sim"（默认）：占位证明（"sim-attest-" 前缀），链侧占位校验直接通过；
//   - "file"：读取预先生成的真实 DCAP v3 quote 文件（hex 或 base64），
//     并校验其 ISV report 的 report data 与本 enclave 签名公钥的绑定。
//
// report data 绑定约定（与链侧 blockEmulator/tee_attestation 一致）：
//
//	reportData(64B) = SHA256(pk_o 的 PEM 字符串字节) || 0^32
package attestation

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
)

// SimPrefix 占位证明前缀，与链侧 tee_registry.SimAttestationPrefix 一致。
const SimPrefix = "sim-attest-"

// DCAP v3 quote 内 ISV report 的 report data 偏移：
// 48B quote header + 320B（REPORT 内 reportData 偏移）= 368，长度 64B。
const (
	quoteMinLen        = 48 + 384 // header + REPORT
	reportDataOffset   = 48 + 320
	reportDataLen      = 64
)

// ReportDataForPublicKey 计算 enclave 签名公钥与 quote report data 的绑定值。
func ReportDataForPublicKey(publicKey string) [reportDataLen]byte {
	var rd [reportDataLen]byte
	h := sha256.Sum256([]byte(publicKey))
	copy(rd[:sha256.Size], h[:])
	return rd
}

// Provider 是 quote 来源抽象。真实 TEE 环境下可实现为调用
// DCAP QGL / Nitro NSM 生成 quote（reportData 作为 user data 传入）。
type Provider interface {
	// Quote 以 reportData（公钥绑定值）为 user data 生成/读取 quote。
	Quote(reportData [reportDataLen]byte) ([]byte, error)
}

// SimQuoteProvider 占位证明提供者：无真实 TEE 时使用，输出
// "sim-attest-" 前缀的占位串，链侧占位校验直接通过。
type SimQuoteProvider struct {
	EnclaveID string // 为空时以公钥摘要派生
}

func (p *SimQuoteProvider) Quote(reportData [reportDataLen]byte) ([]byte, error) {
	id := p.EnclaveID
	if id == "" {
		id = hex.EncodeToString(reportData[:8])
	}
	return []byte(SimPrefix + id), nil
}

// FileQuoteProvider 从文件读取预生成的真实 DCAP v3 quote（hex 或 base64
// 编码），并校验其 report data 与期望绑定值一致——quote 已签名，无法回填，
// 因此生成 quote 时必须以同一公钥绑定值作为 user data。
type FileQuoteProvider struct {
	Path string
}

func (p *FileQuoteProvider) Quote(reportData [reportDataLen]byte) ([]byte, error) {
	raw, err := os.ReadFile(p.Path)
	if err != nil {
		return nil, fmt.Errorf("read quote file: %v", err)
	}
	s := strings.TrimSpace(string(raw))
	quote, err := hex.DecodeString(strings.TrimPrefix(s, "0x"))
	if err != nil {
		// 非 hex 时尝试 base64
		if quote, err = base64.StdEncoding.DecodeString(s); err != nil {
			return nil, fmt.Errorf("quote file is neither hex nor base64: %v", err)
		}
	}
	if len(quote) < quoteMinLen {
		return nil, fmt.Errorf("quote too short: %d bytes (expect >= %d for DCAP v3)", len(quote), quoteMinLen)
	}
	if !bytes.Equal(quote[reportDataOffset:reportDataOffset+reportDataLen], reportData[:]) {
		return nil, fmt.Errorf("quote report data does not match this enclave's public key binding")
	}
	return quote, nil
}

// Generate 按配置生成注册用远程证明，返回上链字符串：
// file provider 为 "0x" 前缀的 hex quote；sim provider 为占位串。
func Generate(provider Provider, publicKey string) (string, error) {
	rd := ReportDataForPublicKey(publicKey)
	quote, err := provider.Quote(rd)
	if err != nil {
		return "", err
	}
	if _, isSim := provider.(*SimQuoteProvider); isSim {
		return string(quote), nil
	}
	return "0x" + hex.EncodeToString(quote), nil
}

// SaveToFile 将证明写出（供注册 demotool 的 -quotes 目录读取）。
func SaveToFile(path, attestation string) error {
	return os.WriteFile(path, []byte(attestation+"\n"), 0o644)
}
