package middleware

import (
	"crypto/sha256"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The key and thumbprint of RFC 9449 §4.1 and §6.1: what the IdP writes in
// `cnf.jkt` for this key.
func TestProofKey_ThumbprintIsRFC7638(t *testing.T) {
	_, jkt, err := proofKey(map[string]any{
		"kty": "EC",
		"crv": "P-256",
		"x":   "l8tFrhx-34tV3hRICRDY9zCkDlpBhF42UQUfWVAWBFs",
		"y":   "9VE4jf_Ok_o64zbTTlcuNJajHmt6v9TDVrU0CdvGRDA",
	})
	require.NoError(t, err)
	assert.Equal(t, "0ZcOCORZNYy-DWpqq30jZyJGHTN0d2HglBV3uiguA4I", jkt)
}

func TestFirst_ForgetsAProofOnceItIsTooOldToBeAccepted(t *testing.T) {
	d := newDPoPVerifier(&url.URL{Scheme: "https", Host: "grasp-daas.com"})
	now := time.Now()
	until := now.Add(dpopMaxAge + dpopLeeway)

	for i := range maxProofsByKey {
		require.NoError(t, d.first("key", sha256.Sum256([]byte{byte(i), byte(i >> 8)}), until, now))
	}
	fresh := sha256.Sum256([]byte("fresh"))
	assert.ErrorIs(t, d.first("key", fresh, until, now), errProofBudget)
	assert.ErrorIs(t, d.first("key", sha256.Sum256([]byte{0, 0}), until, now), errProofUsed)

	assert.NoError(t, d.first("key", fresh, until.Add(time.Hour), until), "the old proofs are forgotten")
	assert.Equal(t, 1, d.count)
}

func TestProofKey_RejectsAPointOffTheCurve(t *testing.T) {
	_, _, err := proofKey(map[string]any{
		"kty": "EC",
		"crv": "P-256",
		"x":   "l8tFrhx-34tV3hRICRDY9zCkDlpBhF42UQUfWVAWBFs",
		"y":   "l8tFrhx-34tV3hRICRDY9zCkDlpBhF42UQUfWVAWBFs",
	})
	assert.Error(t, err)
}
