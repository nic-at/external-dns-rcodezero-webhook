package provider

import (
	"net/netip"
	"strconv"
	"strings"

	"sigs.k8s.io/external-dns/endpoint"
)

// Record types that external-dns has no constant for.
const (
	recordTypeALIAS = "ALIAS"
	recordTypeSPF   = "SPF"
)

// maxTXTChunk is the longest character-string a TXT record can carry (RFC 1035).
const maxTXTChunk = 255

// isTextType reports whether the record data is a list of character-strings.
func isTextType(recordType string) bool {
	return recordType == endpoint.RecordTypeTXT || recordType == recordTypeSPF
}

// isHostType reports whether the whole record data is one host name.
func isHostType(recordType string) bool {
	switch recordType {
	case endpoint.RecordTypeCNAME, recordTypeALIAS, endpoint.RecordTypeNS, endpoint.RecordTypePTR, endpoint.RecordTypeDNAME:
		return true
	}
	return false
}

// normalizeName returns the lower-case name without trailing dot.
func normalizeName(name string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(name), "."))
}

// fqdn returns the lower-case name with exactly one trailing dot.
func fqdn(name string) string {
	return normalizeName(name) + "."
}

// canonicalTarget brings a target into the form Records() reports, so that the
// plan computed by external-dns does not see differences that are only notation.
func canonicalTarget(recordType, target string) string {
	target = strings.TrimSpace(target)
	switch {
	case recordType == endpoint.RecordTypeA || recordType == endpoint.RecordTypeAAAA:
		if addr, err := netip.ParseAddr(target); err == nil {
			return addr.String()
		}
		return target
	case isTextType(recordType):
		return unquoteTXT(target)
	case isHostType(recordType):
		return normalizeName(target)
	case recordType == endpoint.RecordTypeMX:
		return endpoint.NormalizeMXTarget(lowerLastField(target, 2))
	case recordType == endpoint.RecordTypeSRV:
		return dotLastField(lowerLastField(target, 4), 4)
	}
	return target
}

// apiContent converts a target into the record content the API expects.
func apiContent(recordType, target string) string {
	target = canonicalTarget(recordType, target)
	switch {
	case isTextType(recordType):
		return quoteTXT(target, true)
	case isHostType(recordType):
		return target + "."
	case recordType == endpoint.RecordTypeMX:
		return dotLastField(target, 2)
	}
	return target
}

// lowerLastField lower-cases the last of exactly n whitespace separated fields.
// Anything else is returned unchanged and left for the API to reject.
func lowerLastField(s string, n int) string {
	f := strings.Fields(s)
	if len(f) != n {
		return s
	}
	f[n-1] = strings.ToLower(f[n-1])
	return strings.Join(f, " ")
}

// dotLastField makes sure the last of exactly n fields ends with a dot.
func dotLastField(s string, n int) string {
	f := strings.Fields(s)
	if len(f) != n {
		return s
	}
	f[n-1] = strings.TrimSuffix(f[n-1], ".") + "."
	return strings.Join(f, " ")
}

// unquoteTXT turns the presentation format of TXT record data
// ("part one" "part two") into the text it stands for. Input that is not
// quoted is returned as it is.
func unquoteTXT(s string) string {
	s = strings.TrimSpace(s)
	if len(s) < 2 || s[0] != '"' {
		return s
	}
	var out strings.Builder
	inQuotes := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case !inQuotes:
			switch c {
			case '"':
				inQuotes = true
			case ' ', '\t':
			default:
				return s // text between the strings: not presentation format
			}
		case c == '"':
			inQuotes = false
		case c == '\\':
			if i+3 < len(s) && isDigit(s[i+1]) && isDigit(s[i+2]) && isDigit(s[i+3]) {
				if n, err := strconv.Atoi(s[i+1 : i+4]); err == nil && n <= 255 {
					out.WriteByte(byte(n))
					i += 3
					continue
				}
			}
			if i+1 >= len(s) {
				return s
			}
			i++
			out.WriteByte(s[i])
		default:
			out.WriteByte(c)
		}
	}
	if inQuotes {
		return s
	}
	return out.String()
}

// quoteTXT renders text as TXT record data: quoted, escaped, ASCII only and
// split into character-strings of at most 255 bytes.
//
// With forAPI the result is what has to be sent to the API to get that record
// data stored: the API resolves backslash escapes of a backslash and of a
// quote once before it parses the content, so both need a second level of
// escaping (a quote is sent as \\\"). It leaves \DDD alone and returns stored
// records in the plain presentation format.
func quoteTXT(s string, forAPI bool) string {
	s = unquoteTXT(s)
	escape := `\`
	if forAPI {
		escape = `\\\`
	}
	var out strings.Builder
	out.WriteByte('"')
	for i := 0; i < len(s); i++ {
		if i > 0 && i%maxTXTChunk == 0 {
			out.WriteString(`" "`)
		}
		switch c := s[i]; {
		case c == '"' || c == '\\':
			out.WriteString(escape)
			out.WriteByte(c)
		case c < 0x20 || c > 0x7e:
			out.WriteByte('\\')
			if c < 100 {
				out.WriteByte('0')
			}
			if c < 10 {
				out.WriteByte('0')
			}
			out.WriteString(strconv.Itoa(int(c)))
		default:
			out.WriteByte(c)
		}
	}
	out.WriteByte('"')
	return out.String()
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }
