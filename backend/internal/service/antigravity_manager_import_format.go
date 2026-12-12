package service

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/mail"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	AntigravityManagerImportMaxBytes      = 10 << 20
	AntigravityManagerImportMaxAccounts   = 1000
	AntigravityManagerImportMaxTokenBytes = 16 << 10

	AntigravityManagerImportFormatArray    = "antigravity-manager-array"
	AntigravityManagerImportFormatEnvelope = "antigravity-manager-envelope"

	AntigravityManagerImportCandidate = "candidate"
	AntigravityManagerImportInvalid   = "invalid"
	AntigravityManagerImportDuplicate = "duplicate"
)

// AntigravityManagerImportParseError contains a fixed machine code only. JSON
// decoder errors may include submitted credentials and must not escape here.
type AntigravityManagerImportParseError string

func (e AntigravityManagerImportParseError) Error() string { return string(e) }

// AntigravityManagerImportDocument describes the supported export shape, not an
// authenticated account set. Digest binds confirmation to the exact source
// bytes; it is internal and must not be returned in an import preview.
type AntigravityManagerImportDocument struct {
	Format   string                        `json:"format"`
	Accounts []AntigravityManagerImportRow `json:"accounts"`
	Digest   string                        `json:"-"`
}

// AntigravityManagerImportRow has a zero-based source Index. Email is unverified
// metadata and must never be used as proof of account ownership or identity.
// A candidate still needs credential validation before it can be scheduled.
type AntigravityManagerImportRow struct {
	Index        int    `json:"index"`
	Email        string `json:"email,omitempty"`
	RefreshToken string `json:"-"`
	State        string `json:"state"`
	ErrorCode    string `json:"error_code,omitempty"`
	DuplicateOf  *int   `json:"duplicate_of,omitempty"`
}

// ParseAntigravityManagerImport independently implements the public export data
// contract: an array of {email, refresh_token}, or its accounts-only API envelope.
// It has no network or persistence side effects and accepts no full account
// backup, token-only list, executable configuration, or implicit field mapping.
func ParseAntigravityManagerImport(data []byte) (*AntigravityManagerImportDocument, error) {
	if len(data) > AntigravityManagerImportMaxBytes {
		return nil, AntigravityManagerImportParseError("document_too_large")
	}
	if !utf8.Valid(data) {
		return nil, AntigravityManagerImportParseError("invalid_json")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	first, err := decoder.Token()
	if err != nil {
		return nil, AntigravityManagerImportParseError("invalid_json")
	}

	var rows []AntigravityManagerImportRow
	format := AntigravityManagerImportFormatArray
	switch first {
	case json.Delim('['):
		rows, err = readAntigravityManagerImportRows(decoder)
	case json.Delim('{'):
		format = AntigravityManagerImportFormatEnvelope
		rows, err = readAntigravityManagerImportEnvelope(decoder)
	default:
		return nil, AntigravityManagerImportParseError("unsupported_format")
	}
	if err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, AntigravityManagerImportParseError("invalid_json")
	}
	if len(rows) == 0 {
		return nil, AntigravityManagerImportParseError("empty_accounts")
	}

	// Duplicate detection is intentionally credential-based, local to this
	// document, and not an assertion about the upstream account's identity.
	seen := make(map[[sha256.Size]byte]int, len(rows))
	for i := range rows {
		row := &rows[i]
		if row.State != AntigravityManagerImportCandidate {
			continue
		}
		fingerprint := sha256.Sum256([]byte(row.RefreshToken))
		if previous, exists := seen[fingerprint]; exists {
			row.State = AntigravityManagerImportDuplicate
			row.ErrorCode = "duplicate_credential"
			row.DuplicateOf = &previous
			row.RefreshToken = ""
		} else {
			seen[fingerprint] = row.Index
		}
	}
	digest := sha256.Sum256(data)
	return &AntigravityManagerImportDocument{
		Format: format, Accounts: rows, Digest: hex.EncodeToString(digest[:]),
	}, nil
}

func readAntigravityManagerImportEnvelope(decoder *json.Decoder) ([]AntigravityManagerImportRow, error) {
	var rows []AntigravityManagerImportRow
	seenAccounts := false
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return nil, AntigravityManagerImportParseError("invalid_json")
		}
		if key != "accounts" {
			return nil, AntigravityManagerImportParseError("unsupported_format")
		}
		if seenAccounts {
			return nil, AntigravityManagerImportParseError("ambiguous_fields")
		}
		seenAccounts = true
		start, err := decoder.Token()
		if err != nil {
			return nil, AntigravityManagerImportParseError("invalid_json")
		}
		if start != json.Delim('[') {
			return nil, AntigravityManagerImportParseError("unsupported_format")
		}
		rows, err = readAntigravityManagerImportRows(decoder)
		if err != nil {
			return nil, err
		}
	}
	if end, err := decoder.Token(); err != nil || end != json.Delim('}') {
		return nil, AntigravityManagerImportParseError("invalid_json")
	}
	if !seenAccounts {
		return nil, AntigravityManagerImportParseError("unsupported_format")
	}
	return rows, nil
}

func readAntigravityManagerImportRows(decoder *json.Decoder) ([]AntigravityManagerImportRow, error) {
	rows := make([]AntigravityManagerImportRow, 0)
	for decoder.More() {
		if len(rows) == AntigravityManagerImportMaxAccounts {
			return nil, AntigravityManagerImportParseError("too_many_accounts")
		}
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			return nil, AntigravityManagerImportParseError("invalid_json")
		}
		rows = append(rows, parseAntigravityManagerImportRow(raw, len(rows)))
	}
	if end, err := decoder.Token(); err != nil || end != json.Delim(']') {
		return nil, AntigravityManagerImportParseError("invalid_json")
	}
	return rows, nil
}

func parseAntigravityManagerImportRow(raw json.RawMessage, index int) AntigravityManagerImportRow {
	row := AntigravityManagerImportRow{Index: index, State: AntigravityManagerImportInvalid}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if start, err := decoder.Token(); err != nil || start != json.Delim('{') {
		row.ErrorCode = "invalid_account"
		return row
	}
	fields := make(map[string]json.RawMessage, 2)
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			row.ErrorCode = "invalid_account"
			return row
		}
		name, ok := key.(string)
		if !ok || (name != "email" && name != "refresh_token") {
			row.ErrorCode = "unsupported_fields"
			return row
		}
		if _, exists := fields[name]; exists {
			row.ErrorCode = "ambiguous_fields"
			return row
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			row.ErrorCode = "invalid_account"
			return row
		}
		fields[name] = value
	}
	if end, err := decoder.Token(); err != nil || end != json.Delim('}') {
		row.ErrorCode = "invalid_account"
		return row
	}
	var email string
	if err := json.Unmarshal(fields["email"], &email); err != nil || !validAntigravityManagerImportEmail(email) {
		row.ErrorCode = "invalid_email"
		return row
	}
	row.Email = email
	var refreshToken string
	if err := json.Unmarshal(fields["refresh_token"], &refreshToken); err != nil || !validAntigravityManagerImportToken(refreshToken) {
		row.ErrorCode = "invalid_refresh_token"
		return row
	}
	row.RefreshToken = refreshToken
	row.State = AntigravityManagerImportCandidate
	return row
}

func validAntigravityManagerImportEmail(value string) bool {
	if len(value) == 0 || len(value) > 254 || strings.ContainsAny(value, "\r\n") {
		return false
	}
	address, err := mail.ParseAddress(value)
	return err == nil && address.Name == "" && address.Address == value &&
		!strings.ContainsRune(value, utf8.RuneError)
}

func validAntigravityManagerImportToken(value string) bool {
	if len(value) == 0 || len(value) > AntigravityManagerImportMaxTokenBytes {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) || unicode.IsSpace(r) || r == utf8.RuneError {
			return false
		}
	}
	return true
}
