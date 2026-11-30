package spicedb

import (
	"fmt"
	"strings"
)

// SpiceDB definition, relation and caveat names must match
// [a-z][a-z0-9_]{1,62}[a-z0-9] (3 to 64 characters, no trailing underscore);
// an IR Ident is [a-z][a-z0-9_]{0,63}. Schema keywords are also unusable.
//
// encName maps an IR name to a SpiceDB name: a legal, unreserved name is kept
// as it is; any other name x becomes "zlx_" + x + "z". The two reserved
// prefixes are always encoded, so the map is injective and decName inverts it.
const (
	encPrefix   = "zlx_"
	encSuffix   = "z"
	splitPrefix = "zlt_" // stored half of a split relation (schema.go)
	maxNameLen  = 64
)

// reservedWords are the schema keywords plus the words that are special in
// some positions (self, any, all, use, ...) and the CEL reserved words, which
// matter for caveat parameters. Encoding more than strictly needed is
// harmless; encoding less would be a spurious parse error.
var reservedWords = map[string]bool{
	"definition": true, "caveat": true, "relation": true, "permission": true, "nil": true, "with": true,
	"self": true, "expiration": true, "any": true, "all": true, "use": true, "import": true, "partial": true,
	"and": true, "or": true, "not": true, "from": true, "typechecking": true,
	"as": true, "break": true, "const": true, "continue": true, "else": true, "false": true, "for": true,
	"function": true, "if": true, "in": true, "let": true, "loop": true, "package": true, "namespace": true,
	"null": true, "return": true, "true": true, "var": true, "void": true, "while": true,
	// CEL functions and type names usable as identifiers.
	"size": true, "string": true, "bool": true, "int": true, "uint": true, "double": true, "bytes": true,
	"list": true, "map": true, "type": true, "duration": true, "timestamp": true, "ipaddress": true,
}

func encName(n string) (string, error) {
	legal := len(n) >= 3 && len(n) <= maxNameLen && !strings.HasSuffix(n, "_") && !reservedWords[n] &&
		!strings.HasPrefix(n, encPrefix) && !strings.HasPrefix(n, splitPrefix)
	if legal {
		return n, nil
	}
	e := encPrefix + n + encSuffix
	if len(e) > maxNameLen {
		return "", fmt.Errorf("spicedb: name %q cannot be encoded in %d characters", n, maxNameLen)
	}
	return e, nil
}

func decName(n string) string {
	if strings.HasPrefix(n, encPrefix) && strings.HasSuffix(n, encSuffix) {
		return n[len(encPrefix) : len(n)-len(encSuffix)]
	}
	return n
}

// splitName is the stored relation of a split IR relation.
func splitName(rel string) (string, error) {
	e, err := encName(rel)
	if err != nil {
		return "", err
	}
	if len(splitPrefix)+len(e) > maxNameLen {
		return "", fmt.Errorf("spicedb: split name of relation %q exceeds %d characters", rel, maxNameLen)
	}
	return splitPrefix + e, nil
}

// decRel decodes a SpiceDB relation name, folding a split relation back to
// the IR relation. split reports whether n was the stored half.
func decRel(n string) (rel string, split bool) {
	if rest, ok := strings.CutPrefix(n, splitPrefix); ok {
		return decName(rest), true
	}
	return decName(n), false
}

// Object ids. The IR allows '.' and '@', SpiceDB does not. SpiceDB allows '/',
// the IR does not, so '/' is a free escape character and the map is injective.
var (
	idEnc = strings.NewReplacer(".", "/d", "@", "/a")
	idDec = strings.NewReplacer("/d", ".", "/a", "@")
)

func encID(id string) string { return idEnc.Replace(id) }
func decID(id string) string { return idDec.Replace(id) }
