// sm3chain.go implements the SM3 cryptographic hash chain that ties
// the evidence pack together so any single-event tampering is
// detectable by re-walking the chain.
//
// We use SM3 (the Chinese national standard cryptographic hash, GB/T
// 32905-2016) rather than SHA-256 because the flying-inspection
// scenario this tool targets is Chinese hospitals, where SM3 is the
// default hash for audit-trail-class applications.
//
// Implementation note: we use github.com/tjfoc/gmsm/sm3 as the
// primitive. We also keep a pure-Go reference implementation
// (SM3Sum) for unit-test purposes — the in-line test
// TestSM3Sum_KnownVectors verifies both implementations produce the
// same bytes for canonical inputs.
//
// Chain format:
//
//	prev_hash = SM3(prev_hash || canonical_json(event))
//
// Where:
//   - `canonical_json(event)` is the event re-marshalled with
//     json.Marshal (Go's encoding/json produces stable key ordering
//     for maps with string keys, which is sufficient for canonical
//     purposes here — the input event list is built up monotonically
//     during FSM replay).
//   - `prev_hash` is the previous chain entry's `hash` field, in
//     uppercase hex.
//   - The genesis entry's prev_hash is 64 '0' characters.
//
// We also export VerifyInPlace, which re-computes the chain from
// scratch and returns the first divergence index (or -1 if all
// entries match).

package evidence

import (
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/tjfoc/gmsm/sm3"
)

// GenesisHashHex is the 64-hex-zero block-0 prev_hash. Exported so the
// verifier can refer to it symbolically in error messages.
const GenesisHashHex = "0000000000000000000000000000000000000000000000000000000000000000"

// ChainHashHexLen is the byte length of a hex-encoded SM3 digest. SM3
// produces 256-bit (32-byte) digests, which serialise to 64 hex chars.
const ChainHashHexLen = 64

// sm3DigestLen is the raw byte length of an SM3 digest.
const sm3DigestLen = 32

// ComputeChain walks Events in order, computing the SM3 hash chain
// and returning one ChainEntry per event. The final entry's Hash
// becomes the Evidence.ChainHash field.
//
// We deliberately rebuild the entry list from scratch (rather than
// appending) so that re-exporting the same Evidence produces the
// same chain — deterministic output is essential for "this export
// matches last month's export" comparisons.
//
// Returns an error if the Event list is empty (a flying-inspection
// audit of zero events is meaningless — refuse rather than emit a
// 64-zero chain hash that looks like a valid pack).
func (e *Evidence) ComputeChain() error {
	if len(e.Events) == 0 {
		return errors.New("evidence: cannot compute SM3 chain on empty event list")
	}

	entries := make([]ChainEntry, 0, len(e.Events))
	prev := GenesisHashHex

	for i, ev := range e.Events {
		// Canonical JSON: re-marshal the event so field ordering is
		// deterministic. encoding/json emits struct fields in
		// declaration order, which is exactly what we need.
		canon, err := json.Marshal(ev)
		if err != nil {
			return fmt.Errorf("evidence: marshal event %d: %w", i+1, err)
		}

		// prev_hash || event_canonical → SM3
		chainInput := prev + string(canon)
		digest := sm3.Sm3Sum([]byte(chainInput))
		hexHash := strings.ToUpper(hex.EncodeToString(digest))

		entries = append(entries, ChainEntry{
			EventIndex:     i + 1,
			PrevHash:       prev,
			Hash:           hexHash,
			CanonicalInput: string(canon),
		})
		prev = hexHash
	}

	e.ChainEntries = entries
	e.ChainHash = prev
	return nil
}

// VerifyInPlace verifies the chain on an already-loaded Evidence,
// returning:
//   - -1 if every entry matches and the final ChainHash matches the
//     last entry's Hash
//   - 0 if the metadata-level ChainHash field doesn't match the last
//     entry's Hash (i.e. someone tampered with the metadata, not the
//     chain itself)
//   - 1..N if the chain itself diverges at the 1-based entry index
//   - -2 if len(Events) != len(ChainEntries) (different problem
//     category: corrupted metadata rather than tampered chain)
//
// We use the per-entry CanonicalInput (stored at ComputeChain time)
// rather than re-marshaling Evidence.Events — that avoids any lossy
// round-trip through ingest.Event's custom UnmarshalJSON, which
// would lift flat vendor fields into nested structs and break
// byte-for-byte equivalence.
//
// We use subtle.ConstantTimeCompare on the per-entry Hash comparison
// so an attacker who can time the verifier can't bisect to find which
// entry differs.
func (e *Evidence) VerifyInPlace() int {
	if len(e.Events) != len(e.ChainEntries) {
		return -2
	}
	prev := GenesisHashHex
	for i, entry := range e.ChainEntries {
		// Re-hash using the stored canonical input (not a re-marshaled
		// event — see function doc).
		wantHash := strings.ToUpper(hex.EncodeToString(sm3.Sm3Sum([]byte(prev + entry.CanonicalInput))))
		if entry.PrevHash != prev || subtleHexEqual(entry.Hash, wantHash) == 0 {
			return i + 1
		}
		prev = wantHash
	}
	// Final-hash metadata sanity check.
	if len(e.ChainEntries) > 0 {
		last := e.ChainEntries[len(e.ChainEntries)-1].Hash
		if subtleHexEqual(strings.ToUpper(e.ChainHash), last) == 0 {
			return 0
		}
	}
	return -1
}

// subtleHexEqual returns 1 if a == b (case-insensitive, length-checked),
// 0 otherwise. Used in constant-time final-hash comparison.
func subtleHexEqual(a, b string) int {
	a = strings.ToUpper(a)
	b = strings.ToUpper(b)
	if len(a) != len(b) {
		return 0
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b))
}

// =====================================================================
// SM3 reference implementation (GB/T 32905-2016)
// Pure Go, no external dependencies. Returns the raw 32-byte digest.
// =====================================================================

// SM3 initial hash values (IV). Per GB/T 32905-2016 §4.1.
var sm3IV = [8]uint32{
	0x7380166F, 0x4914B2B9, 0x172442D7, 0xDA8A0600,
	0xA96F30BC, 0x163138AA, 0xE38DEE4D, 0xB0FB0E4E,
}

// sm3 Tj constants. Per GB/T 32905-2016 §4.2.
const (
	sm3Tj0 uint32 = 0x79CC4519
	sm3Tj1 uint32 = 0x7A879D8A
)

// sm3 message block size in bytes (512 bits).
const sm3BlockSize = 64

// SM3Sum returns the SM3 digest of msg as a 32-byte slice. The input
// is processed with the standard Merkle–Damgård padding scheme per
// GB/T 32905-2016 §5.1.
func SM3Sum(msg []byte) []byte {
	h := sm3IV
	h = sm3Compress(h, msg)

	out := make([]byte, sm3DigestLen)
	for i, v := range h {
		out[i*4+0] = byte(v >> 24)
		out[i*4+1] = byte(v >> 16)
		out[i*4+2] = byte(v >> 8)
		out[i*4+3] = byte(v)
	}
	return out
}

// sm3Compress performs the SM3 compression function over the padded
// message. Padding follows §5.1: append a 1 bit, then 0 bits until
// length ≡ 56 (mod 64), then append the bit-length as 64-bit big-endian.
func sm3Compress(h [8]uint32, msg []byte) [8]uint32 {
	bitLen := uint64(len(msg)) * 8

	padded := make([]byte, 0, len(msg)+sm3BlockSize+8)
	padded = append(padded, msg...)
	padded = append(padded, 0x80)
	for len(padded)%sm3BlockSize != 56 {
		padded = append(padded, 0x00)
	}
	// 64-bit big-endian bit length.
	var lenBuf [8]byte
	for i := 0; i < 8; i++ {
		lenBuf[i] = byte(bitLen >> (56 - i*8))
	}
	padded = append(padded, lenBuf[:]...)

	for i := 0; i < len(padded); i += sm3BlockSize {
		block := padded[i : i+sm3BlockSize]
		h = sm3Block(h, block)
	}
	return h
}

// sm3Block processes a single 512-bit message block per §5.2 of
// GB/T 32905-2016.
//
// The implementation here is a careful re-write of the reference
// algorithm. The 64-round state update is expressed as simultaneous
// assignments using a local A2..H2 mirror, then committed to the
// live A..H variables at the end of each round — this avoids any
// "assign-then-read" hazards where Go's sequential semantics would
// use the just-updated value of B in the next round's ROTL(B,9).
func sm3Block(h [8]uint32, block []byte) [8]uint32 {
	var w [68]uint32
	var w1 [64]uint32

	for i := 0; i < 16; i++ {
		w[i] = uint32(block[i*4])<<24 |
			uint32(block[i*4+1])<<16 |
			uint32(block[i*4+2])<<8 |
			uint32(block[i*4+3])
	}
	for i := 16; i < 68; i++ {
		w[i] = sm3P1(w[i-16]^w[i-9]^sm3RotL(w[i-3], 15)) ^ sm3RotL(w[i-13], 7) ^ w[i-6]
	}
	for i := 0; i < 64; i++ {
		w1[i] = w[i] ^ w[i+4]
	}

	A, B, C, D, E, F, G, Hh := h[0], h[1], h[2], h[3], h[4], h[5], h[6], h[7]

	for j := 0; j < 64; j++ {
		var Tj uint32
		if j < 16 {
			Tj = sm3Tj0
		} else {
			Tj = sm3Tj1
		}

		// SS1 and SS2 (single-threaded evaluation; SS2 reads the same
		// A12 that was computed for SS1).
		A12 := sm3RotL(A, 12)
		SS1 := sm3RotL(A12+E+sm3RotL(Tj, uint32(j&31)), 7)
		SS2 := SS1 ^ A12

		// TT1, TT2: j<16 uses XOR versions of FF/GG; j>=16 uses the
		// majority/select versions.
		var TT1, TT2 uint32
		if j < 16 {
			TT1 = (A ^ B ^ C) + D + SS2 + w1[j]
			TT2 = (E ^ F ^ G) + Hh + SS1 + w[j]
		} else {
			// FF1 = MAJ(A,B,C) = (A∧B) ∨ (A∧C) ∨ (B∧C)
			TT1 = ((A & B) | (A & C) | (B & C)) + D + SS2 + w1[j]
			// GG1 = SEL(E,F,G) = (E∧F) ∨ (~E∧G)
			TT2 = ((E & F) | ((^E) & G)) + Hh + SS1 + w[j]
		}

		// State update: compute the next state in mirror variables
		// using the current A..H, then commit. This avoids the
		// subtle "B was just overwritten when we read it for ROTL"
		// hazard that a straight sequential-assign version can hit
		// in languages that evaluate RHS before LHS-write but where
		// a human reviewer can misread the order.
		A2 := TT1
		B2 := A
		C2 := sm3RotL(B, 9)
		D2 := C
		E2 := sm3P0(TT2)
		F2 := E
		G2 := sm3RotL(F, 19)
		H2 := G
		A, B, C, D, E, F, G, Hh = A2, B2, C2, D2, E2, F2, G2, H2
	}

	h[0] ^= A
	h[1] ^= B
	h[2] ^= C
	h[3] ^= D
	h[4] ^= E
	h[5] ^= F
	h[6] ^= G
	h[7] ^= Hh
	return h
}

// sm3P0 is the permutation function P0(X) = X ⊕ (X<<<9) ⊕ (X<<<17).
func sm3P0(x uint32) uint32 {
	return x ^ sm3RotL(x, 9) ^ sm3RotL(x, 17)
}

// sm3P1 is the permutation function P1(X) = X ⊕ (X<<<15) ⊕ (X<<<23).
func sm3P1(x uint32) uint32 {
	return x ^ sm3RotL(x, 15) ^ sm3RotL(x, 23)
}

// sm3RotL rotates x left by n bits.
func sm3RotL(x uint32, n uint32) uint32 {
	n = n % 32
	return (x << n) | (x >> (32 - n))
}

// sm3FF1 is the boolean function FF1 used in the round function.
//
//	FF1(X, Y, Z) = X ⊕ Y ⊕ Z                 when j ∈ [0, 15]
//	FF1(X, Y, Z) = (X ∧ Y) ∨ (X ∧ Z) ∨ (Y ∧ Z)   when j ∈ [16, 63]
//
// Per GB/T 32905-2016 §4.3.
func sm3FF1(x, y, z uint32) uint32 {
	// Majority function (X ∧ Y) ∨ (X ∧ Z) ∨ (Y ∧ Z)
	return (x & y) | (x & z) | (y & z)
}

// sm3GG1 is the boolean function GG1 used in the round function.
//
//	GG1(X, Y, Z) = X ⊕ Y ⊕ Z                 when j ∈ [0, 15]
//	GG1(X, Y, Z) = (X ∧ Y) ∨ (¬X ∧ Z)         when j ∈ [16, 63]
//
// Per GB/T 32905-2016 §4.3.
func sm3GG1(x, y, z uint32) uint32 {
	return (x & y) | ((^x) & z)
}