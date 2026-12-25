package worklocalbroker

import (
	"bytes"
	"errors"
	"testing"
)

func TestSecretRoundTripNeedsExactlyThirtyTwoBytes(t *testing.T) {
	secret, err := NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	if len(secret) != SecretBytes {
		t.Fatalf("secret length = %d, want %d", len(secret), SecretBytes)
	}
	other, err := NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(secret, other) {
		t.Fatal("two secrets are equal")
	}

	var buf bytes.Buffer
	if err := WriteSecret(&buf, secret); err != nil {
		t.Fatal(err)
	}
	got, err := ReadSecret(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, secret) {
		t.Fatal("read secret differs from the written one")
	}

	if _, err := ReadSecret(bytes.NewReader(secret[:SecretBytes-1])); !errors.Is(err, ErrSecret) {
		t.Fatalf("read of 31 bytes: %v, want ErrSecret", err)
	}
	if err := WriteSecret(&buf, secret[:SecretBytes-1]); !errors.Is(err, ErrSecret) {
		t.Fatalf("write of 31 bytes: %v, want ErrSecret", err)
	}
}
