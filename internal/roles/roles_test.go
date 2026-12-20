package roles

import "testing"

func TestIsMember(t *testing.T) {
	cases := map[string]bool{
		"system:serviceaccount:bp:tiny-member-yuliya": true,
		"system:admin":                          false,
		"system:serviceaccount:bp:tiny-session": false,
		"system:serviceaccount:bp:tiny-memberx": false,
		"tiny-member-yuliya":                    false,
		"system:serviceaccount:bp:tiny-member-": false,
	}
	for u, want := range cases {
		if got := IsMember(u); got != want {
			t.Errorf("IsMember(%q) = %v, want %v", u, got, want)
		}
	}
}

func TestMemberNameRoundTrip(t *testing.T) {
	u := MemberUsername("bp", "yuliya")
	if u != "system:serviceaccount:bp:tiny-member-yuliya" {
		t.Fatalf("MemberUsername = %q", u)
	}
	name, ok := MemberName(u)
	if !ok || name != "yuliya" {
		t.Fatalf("MemberName(%q) = %q, %v", u, name, ok)
	}
	if _, ok := MemberName("system:admin"); ok {
		t.Fatal("system:admin read as a member")
	}
	if _, ok := MemberName("system:serviceaccount:bp:tiny-session"); ok {
		t.Fatal("the session account read as a member")
	}
}

func TestValidMemberName(t *testing.T) {
	for _, ok := range []string{"yuliya", "a", "anna-2", "a23456789012345678901234567890"} {
		if err := ValidMemberName(ok); err != nil {
			t.Errorf("ValidMemberName(%q) = %v", ok, err)
		}
	}
	for _, bad := range []string{"", "Yuliya", "2anna", "-a", "a_b", "a234567890123456789012345678901", "a:b",
		"ann--b", "ann-"} {
		err := ValidMemberName(bad)
		if err == nil {
			t.Errorf("ValidMemberName(%q) accepted", bad)
		} else if err.Error() != "a person's name here is lowercase letters, digits and dashes, at most 30" {
			t.Errorf("message = %q", err)
		}
	}
}

func TestMemberNameKeepsHelperNamesApart(t *testing.T) {
	for _, bad := range []string{"agent", "agent-x", "x-agent", "a-agent-b"} {
		if err := ValidMemberName(bad); err == nil {
			t.Errorf("ValidMemberName(%q) accepted", bad)
		}
	}
	if err := ValidMemberName("agentur"); err != nil {
		t.Errorf("agentur: %v", err)
	}
	if HelperPrefix("ann") != "m-ann--" {
		t.Fatalf("HelperPrefix = %q", HelperPrefix("ann"))
	}
}
