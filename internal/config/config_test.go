package config

import (
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

var (
	audA = strings.Repeat("a", 64)
	audB = strings.Repeat("b", 64)
)

func good() map[string]string {
	return map[string]string{
		"BROWSER_MCP_SITE_URL":        "https://browser.harbourstays.example",
		"BROWSER_MCP_ACCESS_TEAM":     "harbour.cloudflareaccess.com",
		"BROWSER_MCP_ACCESS_AUD_SITE": audA,
		"BROWSER_MCP_ACCESS_AUD_MCP":  audB,
		"BROWSER_MCP_OWNER":           " Sam@Example.com ",
	}
}

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func with(name, value string) map[string]string {
	m := good()
	m[name] = value
	return m
}

func TestTheGateReadsItsSettings(t *testing.T) {
	t.Parallel()
	got, err := loadGate(env(good()))
	want := Gate{
		Site: "https://browser.harbourstays.example", Team: "harbour.cloudflareaccess.com",
		AudienceSite: audA, AudienceMCP: audB, Owner: "sam@example.com",
	}
	if err != nil || got != want {
		t.Errorf("got %+v, %v", got, err)
	}
}

func TestOneMessageNamesEveryMissingSetting(t *testing.T) {
	t.Parallel()
	got, err := loadGate(env(nil))
	if err == nil || got != (Gate{}) {
		t.Fatalf("got %+v, %v", got, err)
	}
	for _, name := range []string{"SITE_URL", "ACCESS_TEAM", "ACCESS_AUD_SITE", "ACCESS_AUD_MCP", "OWNER"} {
		if !strings.Contains(err.Error(), "BROWSER_MCP_"+name+" is missing") {
			t.Errorf("%s is not named: %v", name, err)
		}
	}
}

func TestAWrongSettingStopsTheGateAndIsNotRepeated(t *testing.T) {
	t.Parallel()
	for name, values := range map[string][]string{
		"SITE_URL": {
			"http://browser.harbourstays.example", "https://browser.harbourstays.example/", "https://Browser.harbourstays.example",
			"https://someone@browser.harbourstays.example", "https://browser.harbourstays.example:443",
			"https://browser.harbourstays.example:", "https://browser.harbourstays.example:99999",
			"https://10.11.12.13", "https://[::1]", "https://localhost", "https://browser.harbourstays.example.",
		},
		"ACCESS_TEAM":     {"harbour", "https://harbour.cloudflareaccess.com", "harbour.cloudflareaccess.com.example.org"},
		"ACCESS_AUD_SITE": {"abc", strings.Repeat("A", 64), audB},
		"OWNER":           {"sam", "sam@example", "sam@example.com,alex@example.com", "Sam <sam@example.com>"},
	} {
		for _, value := range values {
			_, err := loadGate(env(with("BROWSER_MCP_"+name, value)))
			if err == nil || !strings.Contains(err.Error(), "BROWSER_MCP_"+name) {
				t.Errorf("%s=%q: %v", name, value, err)
			} else if strings.Contains(err.Error(), value) && value != "harbour" && value != "sam" {
				t.Errorf("%s: the message repeats the value: %v", name, err)
			}
		}
	}
}

// Every value the example file carries, but for those that are fit to keep as they are or that the program never reads.
func TestNoValueOfTheExampleFileIsTaken(t *testing.T) {
	t.Parallel()
	file, err := os.ReadFile("../../deploy/.env.example")
	if err != nil {
		t.Fatal(err)
	}
	example := map[string]string{}
	for line := range strings.Lines(string(file)) {
		name, value, ok := strings.Cut(strings.TrimPrefix(strings.TrimSpace(line), "# "), "=")
		if ok && !strings.Contains(name, " ") {
			example[name] = value
		}
	}
	for _, name := range []string{"BROWSER_MCP_IMAGE", "BROWSER_MCP_PORT", "BROWSER_MCP_UPDATE_HOUR", "TZ"} {
		if _, ok := example[name]; !ok {
			t.Errorf("%s is not in the file", name)
		}
		delete(example, name)
	}
	if len(example) != 8 {
		t.Fatalf("read %d settings from the file", len(example))
	}

	_, gateErr := loadGate(env(example))
	egressEnv := with("BROWSER_MCP_SITE_URL", example["BROWSER_MCP_SITE_URL"])
	for _, name := range []string{"BROWSER_MCP_BLOCKED_SITES", "BROWSER_MCP_BLOCKED_HOMES", "BROWSER_MCP_RESOLVER"} {
		egressEnv[name] = example[name]
	}
	_, egressErr := loadEgress(env(egressEnv))
	for name := range example {
		refused := false
		for _, err := range []error{gateErr, egressErr} {
			refused = refused || err != nil && strings.Contains(err.Error(), name+" still holds the example's value")
		}
		if !refused {
			t.Errorf("the example's %s was taken", name)
		}
	}
}

func TestTheSitesOwnHostIsAlwaysBlocked(t *testing.T) {
	t.Parallel()
	for set, want := range map[string][]string{
		"":                               {"browser.harbourstays.example"},
		"apps.harbourstays.example":      {"apps.harbourstays.example", "browser.harbourstays.example"},
		"HarbourStays.example.":          {"harbourstays.example"},
		"urstays.example":                {"urstays.example", "browser.harbourstays.example"},
		"a.browser.harbourstays.example": {"a.browser.harbourstays.example", "browser.harbourstays.example"},
	} {
		m := with("BROWSER_MCP_BLOCKED_SITES", set)
		m["BROWSER_MCP_SITE_URL"] += ":8443"
		o, err := loadEgress(env(m))
		if err != nil || !slices.Equal(o.BlockedSites, want) {
			t.Errorf("%q: %q, %v", set, o.BlockedSites, err)
		}
	}
}

func TestTheProxyReadsItsListsAndNeedsNothingOfTheGates(t *testing.T) {
	t.Parallel()
	o, err := loadEgress(env(map[string]string{
		"BROWSER_MCP_SITE_URL":      "https://browser.harbourstays.example",
		"BROWSER_MCP_BLOCKED_HOMES": "home.harbourstays.example, other.harbourstays.example",
		"BROWSER_MCP_RESOLVER":      "10.11.12.13,10.11.12.13:5353",
	}))
	if err != nil || o.Map != nil ||
		!reflect.DeepEqual(o.BlockedHomes, []string{"home.harbourstays.example", "other.harbourstays.example"}) ||
		!reflect.DeepEqual(o.Resolvers, []string{"10.11.12.13", "10.11.12.13:5353"}) {
		t.Errorf("got %+v, %v", o, err)
	}
}

func TestASettingTheProxyWouldIgnoreOrMisreadStopsIt(t *testing.T) {
	t.Parallel()
	for name, values := range map[string][]string{
		// Each of these would be taken and block nothing, or nothing would ever open.
		"BLOCKED_SITES": {".harbourstays.example", "*.harbourstays.example", "https://harbourstays.example", "a..example"},
		"BLOCKED_HOMES": {"home", "home.harbourstays.example:443", "2130706433", "93.184.216.34/32"},
		// A name would be looked up by the resolver that knows the other containers.
		"RESOLVER": {"dns.harbourstays.example", "egress", "::1", "10.11.12.13:0"},
		"SITE_URL": {""},
	} {
		for _, value := range values {
			_, err := loadEgress(env(with("BROWSER_MCP_"+name, value)))
			if err == nil || !strings.Contains(err.Error(), "BROWSER_MCP_"+name) {
				t.Errorf("%s=%q: %v", name, value, err)
			}
		}
	}
}

func TestABlockedHomeMayBeAnAddress(t *testing.T) {
	t.Parallel()
	o, err := loadEgress(env(with("BROWSER_MCP_BLOCKED_HOMES",
		"93.184.216.34, 198.41.0.4")))
	want := []string{"93.184.216.34", "198.41.0.4"}
	if err != nil || !slices.Equal(o.BlockedHomes, want) {
		t.Errorf("%q, %v", o.BlockedHomes, err)
	}
}

// An address from inside the network is not the one a site sees, so the owner has misunderstood.
func TestAHomeAddressThatIsRefusedAnywayIsSaidToBeNoHomes(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"10.11.12.13", "192.0.2.1"} {
		_, err := loadEgress(env(with("BROWSER_MCP_BLOCKED_HOMES", value)))
		if err == nil || !strings.Contains(err.Error(), "private") || strings.Contains(err.Error(), value) {
			t.Errorf("%q: %v", value, err)
		}
	}
}

func TestAnIPv6AddressIsSaidToNeedNoEntry(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"BROWSER_MCP_BLOCKED_HOMES", "BROWSER_MCP_BLOCKED_SITES"} {
		for _, value := range []string{"2001:db8::1", "2001:db8:1::/56", "[2001:db8::1]", "::ffff:198.41.0.4"} {
			_, err := loadEgress(env(with(name, value)))
			if err == nil || !strings.Contains(err.Error(), "IPv6 needs no entry") || strings.Contains(err.Error(), value) {
				t.Errorf("%s=%q: %v", name, value, err)
			}
		}
	}
}

// A name leading to an address listed here would pass, so the message sends it to the homes.
func TestAnAddressAmongTheBlockedSitesIsSentToTheHomes(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"93.184.216.34", "2130706433", "0x7f.1"} {
		_, err := loadEgress(env(with("BROWSER_MCP_BLOCKED_SITES", value)))
		if err == nil || !strings.Contains(err.Error(), "BROWSER_MCP_BLOCKED_HOMES") {
			t.Errorf("%q: %v", value, err)
		}
	}
}

func TestTheUpdateHourAndItsZone(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		hour, zone string
		want       int
		ok         bool
	}{
		{"", "", 4, true},
		{"0", "Europe/London", 0, true},
		{"23", ":UTC", 23, true},
		{"24", "", 0, false},
		{"-1", "", 0, false},
		{"five", "", 0, false},
		{"5", "Europe/Nowhere", 0, false},
	} {
		got, err := loadUpdateHour(env(map[string]string{"BROWSER_MCP_UPDATE_HOUR": c.hour, "TZ": c.zone}))
		if got != c.want || (err == nil) != c.ok {
			t.Errorf("hour %q, zone %q: %d, %v", c.hour, c.zone, got, err)
		}
	}
}
