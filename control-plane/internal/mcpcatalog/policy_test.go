package mcpcatalog

import "testing"

func TestPolicyAdmits(t *testing.T) {
	badges := []Badge{BadgeOfficial, BadgePublisherOwnDomain, BadgeThirdParty, BadgeOperatorNotConfirmed, BadgeNotJudged, BadgeWarning, Badge("tenant-approved-later")}
	want := map[Policy][]bool{
		PolicyOfficial:   {true, false, false, false, false, false, false},
		PolicyOwnDomain:  {true, true, false, false, false, false, false},
		PolicyNotWarning: {true, true, true, true, true, false, false},
		Policy("wider"):  {true, false, false, false, false, false, false},
	}
	for p, row := range want {
		for i, b := range badges {
			if got := p.Admits(b); got != row[i] {
				t.Errorf("%s admits %s = %v, want %v", p, b, got, row[i])
			}
		}
	}
}

func TestPolicyOf(t *testing.T) {
	cases := []struct {
		stored    string
		want      Policy
		isDefault bool
	}{
		{"", PolicyOfficial, true},
		{"official", PolicyOfficial, false},
		{"own-domain", PolicyOwnDomain, false},
		{"not-warning", PolicyNotWarning, false},
		// A level from a newer build falls back to the narrowest, never to "anything".
		{"everything", PolicyOfficial, false},
		{"Not-Warning", PolicyOfficial, false},
	}
	for _, c := range cases {
		p, d := PolicyOf(c.stored)
		if p != c.want || d != c.isDefault {
			t.Errorf("PolicyOf(%q) = %s %v, want %s %v", c.stored, p, d, c.want, c.isDefault)
		}
	}
	if ValidPolicy("") || !ValidPolicy("own-domain") {
		t.Error("ValidPolicy must accept the three levels only")
	}
}
