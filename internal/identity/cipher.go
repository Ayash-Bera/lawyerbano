package identity

import (
	"crypto/aes"
	"crypto/cipher"
	"fmt"
)

type credentialCipher struct{ aead cipher.AEAD }

func NewTokenCipher(key []byte) (TokenCipher, error) {
	if len(key) != 32 {
		return nil, ErrConfiguration
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("initialize credential cipher: %w", ErrConfiguration)
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, fmt.Errorf("initialize authenticated encryption: %w", ErrConfiguration)
	}
	return &credentialCipher{aead: aead}, nil
}

func (c *credentialCipher) Seal(plaintext, binding string) ([]byte, error) {
	if plaintext == "" || binding == "" {
		return nil, ErrUnauthenticated
	}
	return c.aead.Seal(nil, nil, []byte(plaintext), []byte(binding)), nil
}

func (c *credentialCipher) Open(ciphertext []byte, binding string) (string, error) {
	if binding == "" {
		return "", ErrUnauthenticated
	}
	plaintext, err := c.aead.Open(nil, nil, ciphertext, []byte(binding))
	if err != nil {
		return "", fmt.Errorf("decrypt credential: %w", ErrUnauthenticated)
	}
	return string(plaintext), nil
}
