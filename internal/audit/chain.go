package audit

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"slices"
	"strconv"
)

// The version is stored with every entry and is part of what is hashed, so a
// later format is verified beside this one (ADR-0005).
const chainVersion = 1

const hashPrefix = "sha256:"

const genesisHash = hashPrefix + "0000000000000000000000000000000000000000000000000000000000000000"

func hashOf(r Record) string {
	sum := sha256.Sum256(preimage(r))
	return hashPrefix + hex.EncodeToString(sum[:])
}

// preimage writes every field as a netstring, <length>:<bytes>, in a fixed
// order. The length prefix is what keeps two different entries from sharing
// one sequence of bytes.
func preimage(r Record) []byte {
	var b []byte
	b = appendField(b, strconv.Itoa(r.ChainVersion))
	b = appendField(b, strconv.FormatInt(r.Seq, 10))
	b = appendField(b, strconv.FormatInt(r.OccurredAt.UnixMicro(), 10))
	b = appendField(b, r.Tenant)
	b = appendField(b, r.Actor)
	b = appendField(b, r.Action)
	b = appendPairs(b, r.Refs)
	b = appendPairs(b, r.Digests)
	b = appendField(b, r.PrevHash)
	return b
}

func appendField(b []byte, s string) []byte {
	b = strconv.AppendInt(b, int64(len(s)), 10)
	b = append(b, ':')
	b = append(b, s...)
	return append(b, ',')
}

func appendPairs(b []byte, m map[string]string) []byte {
	b = appendField(b, strconv.Itoa(len(m)))
	for _, key := range slices.Sorted(maps.Keys(m)) {
		b = appendField(b, key)
		b = appendField(b, m[key])
	}
	return b
}
