package signer

import (
	"chainmaker.org/chainmaker/common/v2/crypto/asym"
	"chainmaker.org/chainmaker/common/v2/crypto"
)

type KeyPair struct {
	PrivateKey string
	PublicKey  string
}

var GlobalKeyPair KeyPair

func GenKeyPair() (string, string, error) {
	sk, pk, err := asym.GenerateKeyPairPEM(crypto.SM2)
	if err != nil {
		return "", "", err
	}
	return sk, pk, nil
}

func SignData(sk string, digestBytes []byte) ([]byte, error) {
	signature, err := asym.Sign(sk, digestBytes)
	if err != nil {
		return nil, err
	}
	return signature, nil
}