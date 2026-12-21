// Package keycipher implements ports.ProviderKeyCipher with AES-256-GCM under
// a separately configured keyring (IMPL-050 D-B). The current key id seals;
// explicitly retained previous keys only open, so rotation re-seals lazily.
// No method returns or logs key material in an error.
package keycipher
