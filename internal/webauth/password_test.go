package webauth

import (
	"strings"
	"testing"

	"golang.org/x/crypto/argon2"
)

func TestHashVerifyRoundTrip(t *testing.T) {
	hash, err := Hash("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(hash, "$argon2id$v=19$m=65536,t=1,p=4$") {
		t.Fatalf("hash = %q, want an argon2id PHC string", hash)
	}
	if !ValidHash(hash) {
		t.Error("ValidHash(own hash) = false")
	}
	if !Verify(hash, "correct horse battery") {
		t.Error("Verify(right password) = false")
	}
	if Verify(hash, "correct horse batterY") {
		t.Error("Verify(wrong password) = true")
	}
	if Verify(hash, "") {
		t.Error("Verify(empty password) = true")
	}
}

func TestHashIsSalted(t *testing.T) {
	a, err := Hash("the same password")
	if err != nil {
		t.Fatal(err)
	}
	b, err := Hash("the same password")
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Error("two hashes of one password are equal; the salt is not random")
	}
}

func TestVerifyReadsTheCostFromTheHash(t *testing.T) {
	// A hash written with other (cheaper) parameters still verifies.
	salt := []byte("0123456789abcdef")
	// Build it the way a later release with a different cost would.
	key := argon2.IDKey([]byte("pw-for-the-test"), salt, 2, 8*1024, 1, 32)
	hash := encode(8*1024, 2, 1, salt, key)
	if !ValidHash(hash) {
		t.Fatalf("ValidHash(%q) = false", hash)
	}
	if !Verify(hash, "pw-for-the-test") {
		t.Error("Verify with the cost read from the hash failed")
	}
	if Verify(hash, "another-password") {
		t.Error("Verify(wrong password) with a foreign cost = true")
	}
}

func TestInvalidHashes(t *testing.T) {
	good, err := Hash("a password to hash")
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(good, "$")
	with := func(i int, v string) string {
		p := append([]string(nil), parts...)
		p[i] = v
		return strings.Join(p, "$")
	}
	for name, hash := range map[string]string{
		"empty":            "",
		"plain text":       "hunter2",
		"bcrypt":           "$2a$10$abcdefghijklmnopqrstuuabcdefghijklmnopqrstuvwxyz01234",
		"argon2i":          with(1, "argon2i"),
		"old version":      with(2, "v=16"),
		"no params":        with(3, ""),
		"unknown param":    with(3, "m=65536,t=1,p=4,x=1"),
		"zero memory":      with(3, "m=0,t=1,p=4"),
		"huge memory":      with(3, "m=4194304,t=1,p=4"),
		"huge time":        with(3, "m=65536,t=999,p=4"),
		"zero threads":     with(3, "m=65536,t=1,p=0"),
		"too many threads": with(3, "m=65536,t=1,p=200"),
		"short salt":       with(4, "AAAA"),
		"bad salt":         with(4, "!!!!"),
		"short key":        with(5, "AAAA"),
		"huge key":         with(5, strings.Repeat("A", 2000)),
		"missing key":      strings.Join(parts[:5], "$"),
	} {
		t.Run(name, func(t *testing.T) {
			if ValidHash(hash) {
				t.Errorf("ValidHash(%q) = true", hash)
			}
			if Verify(hash, "a password to hash") {
				t.Errorf("Verify against %q = true", hash)
			}
		})
	}
}

func TestCheckPassword(t *testing.T) {
	for name, tc := range map[string]struct {
		password string
		ok       bool
	}{
		"long enough":       {"0123456789", true},
		"unicode counted":   {"пароль-пароль", true},
		"too short":         {"123456789", false},
		"unicode too short": {"пароль", false},
		"only spaces":       {strings.Repeat(" ", 12), false},
		"too long":          {strings.Repeat("a", MaxPasswordBytes+1), false},
		"at the byte limit": {strings.Repeat("a", MaxPasswordBytes), true},
		"empty":             {"", false},
	} {
		t.Run(name, func(t *testing.T) {
			if err := CheckPassword(tc.password); (err == nil) != tc.ok {
				t.Errorf("CheckPassword(%q) = %v, want ok=%v", tc.password, err, tc.ok)
			}
		})
	}
}

func TestCheckUsername(t *testing.T) {
	for name, tc := range map[string]struct {
		username string
		ok       bool
	}{
		"plain":             {"admin", true},
		"with space inside": {"jane doe", true},
		"unicode":           {"žofie", true},
		"empty":             {"", false},
		"leading space":     {" admin", false},
		"trailing space":    {"admin ", false},
		"newline":           {"ad\nmin", false},
		"nul":               {"ad\x00min", false},
		"at the limit":      {strings.Repeat("a", MaxUsernameLength), true},
		"over the limit":    {strings.Repeat("a", MaxUsernameLength+1), false},
	} {
		t.Run(name, func(t *testing.T) {
			if err := CheckUsername(tc.username); (err == nil) != tc.ok {
				t.Errorf("CheckUsername(%q) = %v, want ok=%v", tc.username, err, tc.ok)
			}
		})
	}
}

func TestSameUsername(t *testing.T) {
	if !SameUsername("admin", "admin") {
		t.Error("equal names differ")
	}
	if SameUsername("admin", "Admin") {
		t.Error("usernames are case-sensitive")
	}
	if SameUsername("admin", "admin2") || SameUsername("", "admin") {
		t.Error("different names match")
	}
}
