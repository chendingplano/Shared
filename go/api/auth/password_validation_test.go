package auth

import "testing"

// The rule is length plus upper, lower and digit, and the common-password
// list. A run of letters or digits, or a repeated character, is not refused.
func TestValidatePasswordDefault(t *testing.T) {
	cases := map[string]bool{
		"Example-pass12":   true,
		"Abcd5678xyZ!":     true, // "Abcd" and "5678" used to count as patterns
		"aardvark-Banana1": true, // first letter used four times used to count as a pattern
		"Example-1111x":    true,
		"Shortpass1":       false, // 10 characters
		"example-pass12":   false, // no upper case
		"EXAMPLE-PASS12":   false, // no lower case
		"Example-passss":   false, // no digit
	}
	for password, want := range cases {
		if got := ValidatePasswordDefault(password).Valid; got != want {
			t.Errorf("ValidatePasswordDefault(%q).Valid = %v, want %v", password, got, want)
		}
	}
	if ValidatePassword("Password123", PasswordRequirements{MinLength: 8}).Valid {
		t.Error("a password on the common list should be refused")
	}
}
