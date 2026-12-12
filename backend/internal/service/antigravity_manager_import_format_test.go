//go:build unit

package service

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAntigravityManagerImportAcceptedFormats(t *testing.T) {
	row := `{"email":"Person@example.test","refresh_token":"synthetic-token_+/=-"}`
	for _, tc := range []struct {
		name, data, format string
	}{
		{"downloaded_array", "[" + row + "]", AntigravityManagerImportFormatArray},
		{"api_envelope", `{"accounts":[` + row + "]}", AntigravityManagerImportFormatEnvelope},
	} {
		t.Run(tc.name, func(t *testing.T) {
			document, err := ParseAntigravityManagerImport([]byte(tc.data))
			require.NoError(t, err)
			require.Equal(t, tc.format, document.Format)
			require.Len(t, document.Accounts, 1)
			account := document.Accounts[0]
			require.Equal(t, 0, account.Index)
			require.Equal(t, "Person@example.test", account.Email, "email remains unverified source metadata")
			require.Equal(t, "synthetic-token_+/=-", account.RefreshToken, "credentials must not be normalized")
			require.Equal(t, AntigravityManagerImportCandidate, account.State, "parsing is not authentication")
			require.Empty(t, account.ErrorCode)
			require.Nil(t, account.DuplicateOf)
			digest := sha256.Sum256([]byte(tc.data))
			require.Equal(t, hex.EncodeToString(digest[:]), document.Digest)
		})
	}
}

func TestAntigravityManagerImportRejectsUnsupportedOrAmbiguousDocuments(t *testing.T) {
	const canary = "synthetic-secret-canary"
	for _, tc := range []struct {
		name, data, code string
	}{
		{"empty", "", "invalid_json"},
		{"whitespace", " \r\n\t", "invalid_json"},
		{"empty_array", "[]", "empty_accounts"},
		{"empty_envelope", `{"accounts":[]}`, "empty_accounts"},
		{"null", "null", "unsupported_format"},
		{"string", `"` + canary + `"`, "unsupported_format"},
		{"number", "42", "unsupported_format"},
		{"boolean", "true", "unsupported_format"},
		{"object", "{}", "unsupported_format"},
		{"single_account", `{"email":"x@example.test","refresh_token":"` + canary + `"}`, "unsupported_format"},
		{"null_accounts", `{"accounts":null}`, "unsupported_format"},
		{"object_accounts", `{"accounts":{}}`, "unsupported_format"},
		{"string_accounts", `{"accounts":"` + canary + `"}`, "unsupported_format"},
		{"unknown_envelope_field", `{"accounts":[],"refresh_token":"` + canary + `"}`, "unsupported_format"},
		{"native_backup", `{"type":"sub2api-data","accounts":[],"proxies":[]}`, "unsupported_format"},
		{"duplicate_accounts", `{"accounts":[],"accounts":[]}`, "ambiguous_fields"},
		{"escaped_duplicate_accounts", `{"accounts":[],"\u0061ccounts":[]}`, "ambiguous_fields"},
		{"trailing_object", `[] {"refresh_token":"` + canary + `"}`, "invalid_json"},
		{"trailing_null", `[] null`, "invalid_json"},
		{"trailing_garbage", `[] ` + canary, "invalid_json"},
		{"malformed_string", `[{"refresh_token":"` + canary, "invalid_json"},
		{"invalid_array_close", `[}`, "invalid_json"},
		{"invalid_envelope_close", `{"accounts":[]]`, "invalid_json"},
		{"trailing_comma", `[{"email":"x@example.test","refresh_token":"x"},]`, "invalid_json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			document, err := ParseAntigravityManagerImport([]byte(tc.data))
			require.Nil(t, document)
			var parseError AntigravityManagerImportParseError
			require.ErrorAs(t, err, &parseError)
			require.Equal(t, tc.code, string(parseError))
			require.NotContains(t, err.Error(), canary)
		})
	}
}

func TestAntigravityManagerImportInvalidRowsRemainPreviewable(t *testing.T) {
	for _, tc := range []struct {
		name, row, code string
	}{
		{"null_row", "null", "invalid_account"},
		{"string_row", `"synthetic-secret"`, "invalid_account"},
		{"number_row", "42", "invalid_account"},
		{"boolean_row", "false", "invalid_account"},
		{"array_row", "[]", "invalid_account"},
		{"empty_object", "{}", "invalid_email"},
		{"missing_email", `{"refresh_token":"synthetic-secret"}`, "invalid_email"},
		{"null_email", `{"email":null,"refresh_token":"synthetic-secret"}`, "invalid_email"},
		{"numeric_email", `{"email":42,"refresh_token":"synthetic-secret"}`, "invalid_email"},
		{"object_email", `{"email":{},"refresh_token":"synthetic-secret"}`, "invalid_email"},
		{"missing_token", `{"email":"x@example.test"}`, "invalid_refresh_token"},
		{"null_token", `{"email":"x@example.test","refresh_token":null}`, "invalid_refresh_token"},
		{"numeric_token", `{"email":"x@example.test","refresh_token":42}`, "invalid_refresh_token"},
		{"boolean_token", `{"email":"x@example.test","refresh_token":true}`, "invalid_refresh_token"},
		{"object_token", `{"email":"x@example.test","refresh_token":{}}`, "invalid_refresh_token"},
		{"array_token", `{"email":"x@example.test","refresh_token":[]}`, "invalid_refresh_token"},
		{"full_account_backup", `{"email":"x@example.test","refresh_token":"synthetic-secret","id":"upstream-id"}`, "unsupported_fields"},
		{"executable_configuration", `{"email":"x@example.test","refresh_token":"synthetic-secret","command":"run"}`, "unsupported_fields"},
		{"prototype_field", `{"email":"x@example.test","refresh_token":"synthetic-secret","__proto__":{}}`, "unsupported_fields"},
		{"wrong_case_field", `{"Email":"x@example.test","refresh_token":"synthetic-secret"}`, "unsupported_fields"},
		{"duplicate_email", `{"email":"x@example.test","email":"y@example.test","refresh_token":"synthetic-secret"}`, "ambiguous_fields"},
		{"duplicate_token", `{"email":"x@example.test","refresh_token":"a","refresh_token":"b"}`, "ambiguous_fields"},
		{"escaped_duplicate_token", `{"email":"x@example.test","refresh_token":"a","\u0072efresh_token":"b"}`, "ambiguous_fields"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := "[" + tc.row + `,{"email":"valid@example.test","refresh_token":"synthetic-valid"}]`
			document, err := ParseAntigravityManagerImport([]byte(data))
			require.NoError(t, err, "a bad row must not hide other selectable rows")
			require.Len(t, document.Accounts, 2)
			require.Equal(t, AntigravityManagerImportInvalid, document.Accounts[0].State)
			require.Equal(t, tc.code, document.Accounts[0].ErrorCode)
			require.Empty(t, document.Accounts[0].RefreshToken)
			require.Equal(t, 1, document.Accounts[1].Index)
			require.Equal(t, AntigravityManagerImportCandidate, document.Accounts[1].State)
		})
	}
}

func TestAntigravityManagerImportRejectsInvalidEmailMetadata(t *testing.T) {
	for _, email := range []string{
		"", "not-an-email", " x@example.test", "x@example.test ",
		"Display Name <x@example.test>", "x@example.test (comment)",
		"x@example.test,y@example.test", "x\r\n@example.test",
		strings.Repeat("x", 243) + "@example.test", "x\ufffd@example.test",
	} {
		t.Run(fmt.Sprintf("email_%x", sha256.Sum256([]byte(email))), func(t *testing.T) {
			data, err := json.Marshal([]map[string]any{{"email": email, "refresh_token": "synthetic-token"}})
			require.NoError(t, err)
			document, err := ParseAntigravityManagerImport(data)
			require.NoError(t, err)
			require.Equal(t, "invalid_email", document.Accounts[0].ErrorCode)
			require.Empty(t, document.Accounts[0].Email)
			require.Empty(t, document.Accounts[0].RefreshToken)
		})
	}
}

func TestAntigravityManagerImportPreservesTokensOrRejectsThemWithoutTrimming(t *testing.T) {
	for _, token := range []string{
		"", " synthetic-token", "synthetic-token ", "synthetic token",
		"synthetic\ttoken", "synthetic\r\ntoken", "synthetic\x00token",
		"synthetic\u00a0token", "synthetic\u007ftoken", "synthetic\ufffdtoken",
		strings.Repeat("s", AntigravityManagerImportMaxTokenBytes+1),
	} {
		data, err := json.Marshal([]map[string]string{{"email": "x@example.test", "refresh_token": token}})
		require.NoError(t, err)
		document, err := ParseAntigravityManagerImport(data)
		require.NoError(t, err)
		require.Equal(t, "invalid_refresh_token", document.Accounts[0].ErrorCode)
		require.Empty(t, document.Accounts[0].RefreshToken)
	}
	token := strings.Repeat("s", AntigravityManagerImportMaxTokenBytes)
	data, err := json.Marshal([]map[string]string{{"email": "x@example.test", "refresh_token": token}})
	require.NoError(t, err)
	document, err := ParseAntigravityManagerImport(data)
	require.NoError(t, err)
	require.Equal(t, AntigravityManagerImportCandidate, document.Accounts[0].State)
	require.Equal(t, token, document.Accounts[0].RefreshToken)
}

func TestAntigravityManagerImportRejectsInvalidUnicodeInsteadOfChangingCredentials(t *testing.T) {
	invalidUTF8 := []byte("[{\"email\":\"x@example.test\",\"refresh_token\":\"")
	invalidUTF8 = append(invalidUTF8, 0xff)
	invalidUTF8 = append(invalidUTF8, []byte("\"}]")...)
	document, err := ParseAntigravityManagerImport(invalidUTF8)
	require.Nil(t, document)
	require.EqualError(t, err, "invalid_json")

	for _, escaped := range []string{`\ud800`, `\udfff`} {
		document, err := ParseAntigravityManagerImport([]byte(`[{"email":"x@example.test","refresh_token":"` + escaped + `"}]`))
		require.NoError(t, err)
		require.Equal(t, "invalid_refresh_token", document.Accounts[0].ErrorCode)
	}
}

func TestAntigravityManagerImportDuplicateDetectionDoesNotTrustEmail(t *testing.T) {
	data := []byte(`[
		{"email":"same@example.test","refresh_token":"synthetic-A"},
		{"email":"different@example.test","refresh_token":"synthetic-A"},
		{"email":"same@example.test","refresh_token":"synthetic-B"},
		{"email":"same@example.test","refresh_token":"synthetic-A"}
	]`)
	document, err := ParseAntigravityManagerImport(data)
	require.NoError(t, err)
	require.Equal(t, AntigravityManagerImportCandidate, document.Accounts[0].State)
	require.Equal(t, AntigravityManagerImportCandidate, document.Accounts[2].State, "same email does not prove matching identity")
	for _, index := range []int{1, 3} {
		row := document.Accounts[index]
		require.Equal(t, AntigravityManagerImportDuplicate, row.State)
		require.Equal(t, "duplicate_credential", row.ErrorCode)
		require.NotNil(t, row.DuplicateOf)
		require.Zero(t, *row.DuplicateOf)
		require.Empty(t, row.RefreshToken)
	}
}

func TestAntigravityManagerImportInvalidRowDoesNotClaimLaterCredential(t *testing.T) {
	document, err := ParseAntigravityManagerImport([]byte(`[
		{"email":"invalid","refresh_token":"synthetic-token"},
		{"email":"valid@example.test","refresh_token":"synthetic-token"}
	]`))
	require.NoError(t, err)
	require.Equal(t, AntigravityManagerImportInvalid, document.Accounts[0].State)
	require.Equal(t, AntigravityManagerImportCandidate, document.Accounts[1].State)
}

func TestAntigravityManagerImportLimitsBeforeUnboundedAllocation(t *testing.T) {
	rows := make([]map[string]string, AntigravityManagerImportMaxAccounts)
	for i := range rows {
		rows[i] = map[string]string{"email": "x@example.test", "refresh_token": fmt.Sprintf("synthetic-%d", i)}
	}
	data, err := json.Marshal(rows)
	require.NoError(t, err)
	document, err := ParseAntigravityManagerImport(data)
	require.NoError(t, err)
	require.Len(t, document.Accounts, AntigravityManagerImportMaxAccounts)
	require.Equal(t, 999, document.Accounts[999].Index)
	rows = append(rows, rows[0])
	data, err = json.Marshal(rows)
	require.NoError(t, err)
	document, err = ParseAntigravityManagerImport(data)
	require.Nil(t, document)
	require.EqualError(t, err, "too_many_accounts")

	data = []byte(`[{"email":"x@example.test","refresh_token":"synthetic-token"}]`)
	data = append(data, []byte(strings.Repeat(" ", AntigravityManagerImportMaxBytes-len(data)))...)
	document, err = ParseAntigravityManagerImport(data)
	require.NoError(t, err)
	require.Len(t, document.Accounts, 1)
	document, err = ParseAntigravityManagerImport(append(data, ' '))
	require.Nil(t, document)
	require.EqualError(t, err, "document_too_large")
}

func TestAntigravityManagerImportJSONCannotDiscloseCredentialsOrDigest(t *testing.T) {
	const token = "synthetic-secret-do-not-serialize"
	data := []byte(`[{"email":"x@example.test","refresh_token":"` + token + `"}]`)
	document, err := ParseAntigravityManagerImport(data)
	require.NoError(t, err)
	encoded, err := json.Marshal(document)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), token)
	require.NotContains(t, string(encoded), "refresh_token")
	require.NotContains(t, string(encoded), document.Digest)
	tokenDigest := sha256.Sum256([]byte(token))
	require.NotContains(t, string(encoded), hex.EncodeToString(tokenDigest[:]))
	require.Contains(t, string(encoded), "x@example.test")
	require.Contains(t, string(encoded), `"state":"candidate"`)
}

func TestAntigravityManagerImportDigestBindsExactSourceBytes(t *testing.T) {
	source := []byte(`[{"email":"x@example.test","refresh_token":"synthetic-token"}]`)
	first, err := ParseAntigravityManagerImport(source)
	require.NoError(t, err)
	second, err := ParseAntigravityManagerImport(append(append([]byte{}, source...), '\n'))
	require.NoError(t, err)
	require.Equal(t, first.Accounts, second.Accounts)
	require.NotEqual(t, first.Digest, second.Digest, "confirmation is bound to uploaded source, not a lossy credential normalization")
}
