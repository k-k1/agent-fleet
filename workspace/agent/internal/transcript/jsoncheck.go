package transcript

// maxNesting is encoding/json's limit: a decode rejects a value nested deeper.
const maxNesting = 10000

// jsonState is what jsonCheck expects next.
type jsonState uint8

const (
	jsonValue     jsonState = iota // a value
	jsonElemOrEnd                  // past '[': a value or ']'
	jsonKeyOrEnd                   // past '{': a key or '}'
	jsonKey                        // past an object's ','
	jsonColon                      // past a key
	jsonNext                       // past a value: ',' or a close, nothing at the top level
	jsonString
	jsonEscape // past '\'
	jsonHex    // the digits of a \u escape
	jsonLiteral
	jsonMinus  // past '-'
	jsonZero   // past a leading 0
	jsonInt    // the digits of an integer
	jsonPoint  // past '.'
	jsonFrac   // the digits of a fraction
	jsonExp    // past 'e'
	jsonSign   // past the exponent's sign
	jsonExpInt // the digits of an exponent
	jsonBad
)

// jsonCheck accepts what json.Valid accepts, fed a byte at a time and holding only the open
// containers, so that a line too long to hold can still be rejected as a decode would.
type jsonCheck struct {
	open  []byte // the closing byte of each open container
	lit   string // what is left of true, false or null
	st    jsonState
	hex   int  // the digits of a \u escape still due
	isKey bool // the string being read is a key
}

func (j *jsonCheck) reset() { *j = jsonCheck{open: j.open[:0]} }

// done reports that the input so far is one whole value.
func (j *jsonCheck) done() bool {
	switch j.st {
	case jsonNext, jsonZero, jsonInt, jsonFrac, jsonExpInt:
		return len(j.open) == 0
	}
	return false
}

func (j *jsonCheck) write(c byte) {
	digit := c >= '0' && c <= '9'
	switch j.st {
	case jsonString:
		switch {
		case c == '"' && j.isKey:
			j.st = jsonColon
		case c == '"':
			j.st = jsonNext
		case c == '\\':
			j.st = jsonEscape
		case c < 0x20:
			j.st = jsonBad
		}
		return
	case jsonEscape:
		switch c {
		case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
			j.st = jsonString
		case 'u':
			j.st, j.hex = jsonHex, 4
		default:
			j.st = jsonBad
		}
		return
	case jsonHex:
		if !digit && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			j.st = jsonBad
		} else if j.hex--; j.hex == 0 {
			j.st = jsonString
		}
		return
	case jsonLiteral:
		if c != j.lit[0] {
			j.st = jsonBad
		} else if j.lit = j.lit[1:]; j.lit == "" {
			j.st = jsonNext
		}
		return
	case jsonMinus:
		switch {
		case c == '0':
			j.st = jsonZero
		case digit:
			j.st = jsonInt
		default:
			j.st = jsonBad
		}
		return
	case jsonPoint:
		j.require(digit, jsonFrac)
		return
	case jsonExp:
		if c == '+' || c == '-' {
			j.st = jsonSign
		} else {
			j.require(digit, jsonExpInt)
		}
		return
	case jsonSign:
		j.require(digit, jsonExpInt)
		return
	case jsonZero, jsonInt, jsonFrac:
		switch {
		case digit && j.st != jsonZero:
			return
		case c == '.' && j.st != jsonFrac:
			j.st = jsonPoint
			return
		case c == 'e' || c == 'E':
			j.st = jsonExp
			return
		}
		j.st = jsonNext // the number ended before c
	case jsonExpInt:
		if digit {
			return
		}
		j.st = jsonNext
	}
	if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
		return
	}
	switch j.st {
	case jsonElemOrEnd:
		if c == ']' {
			j.close(c)
			return
		}
		j.value(c)
	case jsonValue:
		j.value(c)
	case jsonKeyOrEnd, jsonKey:
		switch {
		case c == '"':
			j.st, j.isKey = jsonString, true
		case c == '}' && j.st == jsonKeyOrEnd:
			j.close(c)
		default:
			j.st = jsonBad
		}
	case jsonColon:
		j.require(c == ':', jsonValue)
	case jsonNext:
		switch {
		case c == ',' && len(j.open) > 0:
			if j.open[len(j.open)-1] == '}' {
				j.st = jsonKey
			} else {
				j.st = jsonValue
			}
		case c == '}' || c == ']':
			j.close(c)
		default:
			j.st = jsonBad
		}
	}
}

func (j *jsonCheck) require(ok bool, next jsonState) {
	if j.st = next; !ok {
		j.st = jsonBad
	}
}

// value reads the first byte of a value.
func (j *jsonCheck) value(c byte) {
	switch {
	case c == '"':
		j.st, j.isKey = jsonString, false
	case c == '{':
		j.push('}', jsonKeyOrEnd)
	case c == '[':
		j.push(']', jsonElemOrEnd)
	case c == '-':
		j.st = jsonMinus
	case c == '0':
		j.st = jsonZero
	case c > '0' && c <= '9':
		j.st = jsonInt
	case c == 't':
		j.st, j.lit = jsonLiteral, "rue"
	case c == 'f':
		j.st, j.lit = jsonLiteral, "alse"
	case c == 'n':
		j.st, j.lit = jsonLiteral, "ull"
	default:
		j.st = jsonBad
	}
}

func (j *jsonCheck) push(end byte, next jsonState) {
	if len(j.open) == maxNesting {
		j.st = jsonBad
		return
	}
	j.open, j.st = append(j.open, end), next
}

func (j *jsonCheck) close(c byte) {
	n := len(j.open)
	if n == 0 || j.open[n-1] != c {
		j.st = jsonBad
		return
	}
	j.open, j.st = j.open[:n-1], jsonNext
}
