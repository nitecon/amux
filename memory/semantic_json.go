package memory

// This encoder writes the JSON Value representation used by the pinned OKF
// codec before hashing. It is separate from gateway envelope serialization.
import (
	"bytes"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

func semanticJSON(value any) ([]byte, error) {
	var out bytes.Buffer
	if err := writeSemanticJSON(&out, value); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func writeSemanticJSON(out *bytes.Buffer, value any) error {
	switch v := value.(type) {
	case nil:
		out.WriteString("null")
	case bool:
		out.WriteString(strconv.FormatBool(v))
	case string:
		if !utf8.ValidString(v) {
			return fmt.Errorf("semantic JSON string is not UTF-8")
		}
		out.WriteByte('"')
		for _, r := range v {
			switch r {
			case '"', '\\':
				out.WriteByte('\\')
				out.WriteRune(r)
			case '\b':
				out.WriteString(`\b`)
			case '\f':
				out.WriteString(`\f`)
			case '\n':
				out.WriteString(`\n`)
			case '\r':
				out.WriteString(`\r`)
			case '\t':
				out.WriteString(`\t`)
			default:
				if r < 0x20 {
					fmt.Fprintf(out, `\u%04x`, r)
				} else {
					out.WriteRune(r)
				}
			}
		}
		out.WriteByte('"')
	case int64:
		out.WriteString(strconv.FormatInt(v, 10))
	case uint64:
		out.WriteString(strconv.FormatUint(v, 10))
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			out.WriteString("null")
			break
		}
		abs := math.Abs(v)
		if abs != 0 && (abs < 1e-5 || abs >= 1e16) {
			number := strconv.FormatFloat(v, 'e', -1, 64)
			mantissa, exponent, _ := strings.Cut(number, "e")
			sign := exponent[:1]
			digits := strings.TrimLeft(exponent[1:], "0")
			if digits == "" {
				digits = "0"
			}
			if sign == "-" {
				out.WriteString(mantissa + "e-" + digits)
			} else {
				out.WriteString(mantissa + "e+" + digits)
			}
		} else {
			number := strconv.FormatFloat(v, 'f', -1, 64)
			if !strings.Contains(number, ".") {
				number += ".0"
			}
			out.WriteString(number)
		}
	case []any:
		out.WriteByte('[')
		for i, item := range v {
			if i > 0 {
				out.WriteByte(',')
			}
			if err := writeSemanticJSON(out, item); err != nil {
				return err
			}
		}
		out.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(v))
		for key := range v {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		out.WriteByte('{')
		for i, key := range keys {
			if i > 0 {
				out.WriteByte(',')
			}
			if err := writeSemanticJSON(out, key); err != nil {
				return err
			}
			out.WriteByte(':')
			if err := writeSemanticJSON(out, v[key]); err != nil {
				return err
			}
		}
		out.WriteByte('}')
	default:
		return fmt.Errorf("unsupported semantic JSON value %T", value)
	}
	return nil
}
