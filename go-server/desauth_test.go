package main

import "testing"

// Expected value cross-checked independently via:
//   printf '\x30\x07\x07\x07\x07\x07\x07\x07' | \
//     openssl enc -des-ecb -K 6138356539643638 -nopad -provider legacy -provider default | base64
// i.e. DES-ECB encrypting the PKCS7-padded byte 0x30 ("0") with the same
// key index.html's passToToken() uses, independent of this package's own
// implementation.
func TestDesToken(t *testing.T) {
	got, err := desToken("0")
	if err != nil {
		t.Fatalf("desToken returned error: %v", err)
	}
	want := "kpnyFvFnCSI="
	if got != want {
		t.Errorf("desToken(\"0\") = %q, want %q", got, want)
	}
}
