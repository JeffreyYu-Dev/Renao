package files

import (
	"crypto/sha256"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// pathKey is the same for paths that can't exist together everywhere: a Mac normally sees
// no difference between capitals and small letters, or between two ways to write é. It's a
// hash, because Postgres can't index long text. Never change it: old ones wouldn't match.
func pathKey(path string) []byte {
	sum := sha256.Sum256(norm.NFC.Bytes(cases.Fold().Bytes(norm.NFD.Bytes([]byte(path)))))
	return sum[:]
}

// samePath says whether two paths only differ in how accents are written, if at all. It's
// then the same file on two computers.
func samePath(a, b string) bool { return norm.NFC.String(a) == norm.NFC.String(b) }
