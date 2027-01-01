package provider

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-testing/echoprovider"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfversion"
)

// accProvidersWithEcho adds the test "echo" provider, which mirrors an ephemeral
// resource's value into ordinary state so it can be asserted.
func accProvidersWithEcho() map[string]func() (tfprotov6.ProviderServer, error) {
	p := accProviders()
	p["echo"] = echoprovider.NewProviderServer()
	return p
}

// accTarget returns the provider configuration block a test should use and a
// closer to release any resources it allocated. When UAPI_ACC_ENDPOINT is set
// the suite runs against that live router (UAPI_ACC_TOKEN supplies the token);
// otherwise it spins up a fresh in-process mock. Only endpoint-agnostic tests
// (CRUD + id/managed/etag shape) should use this; mock-value-specific tests
// instantiate the mock directly.
func accTarget(t *testing.T) (providerCfg string, closer func()) {
	t.Helper()
	if ep := os.Getenv("UAPI_ACC_ENDPOINT"); ep != "" {
		cfg := fmt.Sprintf("provider \"uapi\" {\n  endpoint = %q\n  token    = %q\n  insecure = true\n}\n",
			ep, os.Getenv("UAPI_ACC_TOKEN"))
		return cfg, func() {}
	}
	m := newMockUAPI()
	return providerHCL(m.URL), m.Close
}

// accErrorCheck skips a live case that the router cannot host: uapi (>= 3.2.0)
// answers 503 to a write into a package whose config file or init script is
// missing there, such as /etc/config/wireless on a box without a radio. The mock
// never answers these, so a mock run still fails on them.
func accErrorCheck(t *testing.T) resource.ErrorCheckFunc {
	return func(err error) error {
		if reason := unhostableReason(err); reason != "" && os.Getenv("UAPI_ACC_ENDPOINT") != "" {
			t.Skip(reason)
		}
		return err
	}
}

var (
	unhostable = regexp.MustCompile(`uapi 503 (config_missing|init_script_missing): `)
	blankLine  = regexp.MustCompile(`\n\s*\n`)
)

// unhostableReason returns the uapi message of such a 503, unwrapped from
// Terraform's diagnostic output, or "" when err is not one.
func unhostableReason(err error) string {
	for _, p := range blankLine.Split(err.Error(), -1) {
		p = strings.Join(strings.Fields(p), " ")
		if loc := unhostable.FindStringIndex(p); loc != nil {
			reason, _, _ := strings.Cut(p[loc[0]:], " request_id: ")
			return reason
		}
	}
	return ""
}

// accProviders serves the real provider in-process; tests point its endpoint at
// a per-test mock uapi server. resource.Test auto-skips unless TF_ACC=1.
func accProviders() map[string]func() (tfprotov6.ProviderServer, error) {
	return map[string]func() (tfprotov6.ProviderServer, error){
		"uapi": providerserver.NewProtocol6WithError(New("test")()),
	}
}

func providerHCL(url string) string {
	return fmt.Sprintf("provider \"uapi\" {\n  endpoint = %q\n  token    = \"test\"\n}\n", url)
}

func TestAccFirewallZone(t *testing.T) {
	m := newMockUAPI()
	defer m.Close()
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{
			{
				Config: providerHCL(m.URL) + `
resource "uapi_firewall_zone" "z" {
  name = "dmz"
  masq = true
}`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet("uapi_firewall_zone.z", "id"),
					resource.TestCheckResourceAttrSet("uapi_firewall_zone.z", "etag"),
					resource.TestCheckResourceAttr("uapi_firewall_zone.z", "managed", "true"),
					resource.TestCheckResourceAttr("uapi_firewall_zone.z", "name", "dmz"),
					resource.TestCheckResourceAttr("uapi_firewall_zone.z", "masq", "true"),
				),
			},
			{
				// update in place
				Config: providerHCL(m.URL) + `
resource "uapi_firewall_zone" "z" {
  name = "dmz"
  masq = false
}`,
				Check: resource.TestCheckResourceAttr("uapi_firewall_zone.z", "masq", "false"),
			},
			{
				ResourceName:      "uapi_firewall_zone.z",
				ImportState:       true,
				ImportStateVerify: true,
			},
		},
	})
}

func TestAccFirewallRule_nestedMatch(t *testing.T) {
	m := newMockUAPI()
	defer m.Close()
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{{
			Config: providerHCL(m.URL) + `
resource "uapi_firewall_rule" "r" {
  target = "ACCEPT"
  match = {
    src_zone  = "wan"
    proto     = ["tcp"]
    dest_port = ["22"]
  }
}`,
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr("uapi_firewall_rule.r", "target", "ACCEPT"),
				resource.TestCheckResourceAttr("uapi_firewall_rule.r", "match.src_zone", "wan"),
				resource.TestCheckResourceAttr("uapi_firewall_rule.r", "match.proto.0", "tcp"),
				resource.TestCheckResourceAttr("uapi_firewall_rule.r", "match.dest_port.0", "22"),
			),
		}},
	})
}

// firewall/nat's match block is the third match shape: nested like a rule, but
// with scalar addresses and ports rather than lists, because firewall4 parses a
// `config nat` section's options as scalars. Only `proto` stays a list.
func TestAccFirewallNat_scalarMatch(t *testing.T) {
	m := newMockUAPI()
	defer m.Close()
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{
			{
				Config: providerHCL(m.URL) + `
resource "uapi_firewall_nat" "n" {
  target = "SNAT"
  snat_ip = "203.0.113.7"
  match = {
    src_zone = "wan"
    src_ip   = "192.168.9.0/24"
    proto    = ["tcp"]
  }
}`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet("uapi_firewall_nat.n", "id"),
					resource.TestCheckResourceAttrSet("uapi_firewall_nat.n", "etag"),
					resource.TestCheckResourceAttr("uapi_firewall_nat.n", "managed", "true"),
					resource.TestCheckResourceAttr("uapi_firewall_nat.n", "target", "SNAT"),
					resource.TestCheckResourceAttr("uapi_firewall_nat.n", "snat_ip", "203.0.113.7"),
					resource.TestCheckResourceAttr("uapi_firewall_nat.n", "match.src_zone", "wan"),
					// scalar, not match.src_ip.0
					resource.TestCheckResourceAttr("uapi_firewall_nat.n", "match.src_ip", "192.168.9.0/24"),
					resource.TestCheckResourceAttr("uapi_firewall_nat.n", "match.proto.0", "tcp"),
				),
			},
			{
				// update in place, including a scalar match field
				Config: providerHCL(m.URL) + `
resource "uapi_firewall_nat" "n" {
  target = "MASQUERADE"
  match = {
    src_zone  = "wan"
    src_ip    = "192.168.10.0/24"
    dest_port = "443"
    proto     = ["tcp"]
  }
}`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("uapi_firewall_nat.n", "target", "MASQUERADE"),
					resource.TestCheckResourceAttr("uapi_firewall_nat.n", "match.src_ip", "192.168.10.0/24"),
					resource.TestCheckResourceAttr("uapi_firewall_nat.n", "match.dest_port", "443"),
				),
			},
			{
				ResourceName:      "uapi_firewall_nat.n",
				ImportState:       true,
				ImportStateVerify: true,
			},
		},
	})
}

// A nat section that matches all egress carries an empty match block rather than
// no match block: the schema requires it (see the note in renderers.go).
func TestAccFirewallNat_emptyMatch(t *testing.T) {
	m := newMockUAPI()
	defer m.Close()
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{{
			Config: providerHCL(m.URL) + `
resource "uapi_firewall_nat" "all" {
  target = "MASQUERADE"
  match  = {}
}`,
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttrSet("uapi_firewall_nat.all", "id"),
				resource.TestCheckResourceAttr("uapi_firewall_nat.all", "target", "MASQUERADE"),
			),
		}},
	})
}

// The validation sweep is opt-in because it re-validates every section on the
// router. With validate set, invalid_sections reports what a write would reject
// today, and skipped_for_scope says where the token was not allowed to look, so
// an empty result is not mistaken for a clean router.
func TestAccDiagnostics_validationSweep(t *testing.T) {
	m := newMockUAPI()
	defer m.Close()
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{{
			Config: providerHCL(m.URL) + `
data "uapi_diagnostics" "swept" {
  validate = true
}`,
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr("data.uapi_diagnostics.swept", "invalid_sections.#", "1"),
				resource.TestCheckResourceAttr("data.uapi_diagnostics.swept", "invalid_sections.0.resource", "firewall/rules"),
				resource.TestCheckResourceAttr("data.uapi_diagnostics.swept", "invalid_sections.0.id", "cfg0a1b2c"),
				resource.TestCheckResourceAttr("data.uapi_diagnostics.swept", "invalid_sections.0.managed", "false"),
				resource.TestCheckResourceAttr("data.uapi_diagnostics.swept", "invalid_sections.0.errors.0.field", "match.dest_port"),
				resource.TestCheckResourceAttr("data.uapi_diagnostics.swept", "swept_resources.0", "firewall:rules"),
				resource.TestCheckResourceAttr("data.uapi_diagnostics.swept", "skipped_for_scope.0", "dhcp:hosts"),
				resource.TestCheckResourceAttr("data.uapi_diagnostics.swept", "state_dirs./var/run/uapi", "true"),
				resource.TestCheckResourceAttr("data.uapi_diagnostics.swept", "state_dirs./var/run/uapi/locks", "false"),
				resource.TestCheckNoResourceAttr("data.uapi_diagnostics.swept", "state_dirs./var/run/uapi/queue"),
			),
		}},
	})
}

// uapi 3.5.0 reports the request bounds it applies and the writes that a killed
// request process left after the commit. A router with nothing interrupted
// sends an empty list, which must read as empty, not null, so length() works.
func TestAccDiagnostics_limitsAndInterruptedWrites(t *testing.T) {
	m := newMockUAPI()
	defer m.Close()
	cfg := providerHCL(m.URL) + `
data "uapi_diagnostics" "d" {}`
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{
			{
				Config: cfg,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("data.uapi_diagnostics.d", "limits.max_body_bytes", "262144"),
					resource.TestCheckResourceAttr("data.uapi_diagnostics.d", "limits.max_body_containers", "2000"),
					resource.TestCheckResourceAttr("data.uapi_diagnostics.d", "limits.body_read_s", "10"),
					resource.TestCheckResourceAttr("data.uapi_diagnostics.d", "limits.reload_budget_s", "20"),
					resource.TestCheckResourceAttr("data.uapi_diagnostics.d", "interrupted_writes.#", "0"),
					resource.TestCheckResourceAttr("data.uapi_diagnostics.d", "stopped_instances.#", "1"),
					resource.TestCheckResourceAttr("data.uapi_diagnostics.d", "stopped_instances.0.service", "dnsmasq"),
					resource.TestCheckResourceAttr("data.uapi_diagnostics.d", "stopped_instances.0.instance", "cfg01411c"),
				),
			},
			{
				// A single-package write lists its staged sections; a batch over
				// several packages has none, and a write may lack a request id.
				PreConfig: func() {
					m.interruptedWrites = []any{
						map[string]any{
							"pid": 4242, "request_id": "req-killed", "packages": []any{"network"},
							"staged": []any{"lan", "wan"}, "started_at": 1893456000, "reload_started": true,
						},
						map[string]any{
							"pid": 4343, "request_id": nil, "packages": []any{"dhcp", "firewall"},
							"staged": nil, "started_at": 1893456001, "reload_started": false,
						},
					}
				},
				Config: cfg,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("data.uapi_diagnostics.d", "interrupted_writes.#", "2"),
					resource.TestCheckResourceAttr("data.uapi_diagnostics.d", "interrupted_writes.0.pid", "4242"),
					resource.TestCheckResourceAttr("data.uapi_diagnostics.d", "interrupted_writes.0.request_id", "req-killed"),
					resource.TestCheckResourceAttr("data.uapi_diagnostics.d", "interrupted_writes.0.packages.0", "network"),
					resource.TestCheckResourceAttr("data.uapi_diagnostics.d", "interrupted_writes.0.staged.#", "2"),
					resource.TestCheckResourceAttr("data.uapi_diagnostics.d", "interrupted_writes.0.started_at", "1893456000"),
					resource.TestCheckResourceAttr("data.uapi_diagnostics.d", "interrupted_writes.0.reload_started", "true"),
					resource.TestCheckNoResourceAttr("data.uapi_diagnostics.d", "interrupted_writes.1.request_id"),
					resource.TestCheckResourceAttr("data.uapi_diagnostics.d", "interrupted_writes.1.packages.#", "2"),
					resource.TestCheckNoResourceAttr("data.uapi_diagnostics.d", "interrupted_writes.1.staged"),
					resource.TestCheckResourceAttr("data.uapi_diagnostics.d", "interrupted_writes.1.reload_started", "false"),
				),
			},
		},
	})
}

// A router with nothing wrong sends an empty invalid_sections. The decode must
// still produce an empty list rather than leaving the slice nil, because the
// framework reflects a nil slice to a null attribute and length()/for_each would
// then fail on the result that means the router is clean.
func TestAccDiagnostics_emptySweepIsEmptyNotNull(t *testing.T) {
	m := newMockUAPI()
	m.emptySweep = true
	defer m.Close()
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{{
			Config: providerHCL(m.URL) + `
data "uapi_diagnostics" "clean" {
  validate = true
}
output "invalid_count" {
  value = length(data.uapi_diagnostics.clean.invalid_sections)
}`,
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr("data.uapi_diagnostics.clean", "invalid_sections.#", "0"),
				resource.TestCheckOutput("invalid_count", "0"),
			),
		}},
	})
}

// dhcp/hosts.tag is a list as of uapi 2.5.0: a response is always an array, even
// for a section stored as a space-separated scalar. match_tag (uapi 3.1.0) is a
// list too, and dnsmasq reads only the list form, so a single tag stays a list.
func TestAccDhcpHost_tagList(t *testing.T) {
	providerCfg, closer := accTarget(t)
	defer closer()
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{{
			Config: providerCfg + `
resource "uapi_dhcp_host" "h" {
  name      = "uapiacc-printer"
  macs      = ["02:00:00:00:31:01"]
  tag       = ["red", "blue"]
  match_tag = ["vc"]
}`,
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr("uapi_dhcp_host.h", "tag.0", "red"),
				resource.TestCheckResourceAttr("uapi_dhcp_host.h", "tag.1", "blue"),
				resource.TestCheckResourceAttr("uapi_dhcp_host.h", "match_tag.#", "1"),
				resource.TestCheckResourceAttr("uapi_dhcp_host.h", "match_tag.0", "vc"),
				resource.TestCheckResourceAttr("uapi_dhcp_host.h", "macs.0", "02:00:00:00:31:01"),
			),
		}},
	})
}

// uci cannot store an empty list, so uapi drops `[]` and reads null back. A
// configured `[]` must still apply cleanly, which is the only way to clear an
// Optional+Computed list, flat or inside `match`.
func TestAccEmptyListClears(t *testing.T) {
	providerCfg, closer := accTarget(t)
	defer closer()
	cfg := func(tags, srcIP string) string {
		return providerCfg + fmt.Sprintf(`
resource "uapi_dhcp_host" "h" {
  macs      = ["02:00:00:00:31:02"]
  tag       = %[1]s
  match_tag = %[1]s
}

resource "uapi_firewall_rule" "r" {
  target = "ACCEPT"
  match  = {
    src_zone = "wan"
    src_ip   = %[2]s
  }
}`, tags, srcIP)
	}
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{
			{
				Config: cfg(`["vc"]`, `["192.0.2.1"]`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("uapi_dhcp_host.h", "match_tag.#", "1"),
					resource.TestCheckResourceAttr("uapi_firewall_rule.r", "match.src_ip.#", "1"),
				),
			},
			{
				Config: cfg(`[]`, `[]`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("uapi_dhcp_host.h", "tag.#", "0"),
					resource.TestCheckResourceAttr("uapi_dhcp_host.h", "match_tag.#", "0"),
					resource.TestCheckResourceAttr("uapi_firewall_rule.r", "match.src_ip.#", "0"),
				),
			},
		},
	})
}

func TestAccWirelessInterface_writeOnlyKey(t *testing.T) {
	m := newMockUAPI()
	defer m.Close()
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{
			{
				Config: providerHCL(m.URL) + `
resource "uapi_wireless_interface" "w" {
  device     = ["radio0"]
  ssid       = "home"
  encryption = "psk2"
  key        = "supersecret"
  r0kh       = ["02:00:00:00:02:00,ap2,0123456789abcdef0123456789abcdef"]
}`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("uapi_wireless_interface.w", "ssid", "home"),
					resource.TestCheckResourceAttr("uapi_wireless_interface.w", "key", "supersecret"),
					resource.TestCheckResourceAttr("uapi_wireless_interface.w", "has_key", "true"),
					resource.TestCheckResourceAttr("uapi_wireless_interface.w", "r0kh.#", "1"),
					resource.TestCheckResourceAttr("uapi_wireless_interface.w", "has_r0kh", "true"),
					resource.TestCheckResourceAttr("uapi_wireless_interface.w", "has_r1kh", "false"),
				),
			},
			{
				ResourceName:            "uapi_wireless_interface.w",
				ImportState:             true,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"key", "r0kh"}, // write-only, never returned
			},
		},
	})
}

// An imported radio and SSID keep the options their configuration does not set when
// another attribute changes: the update is a PUT, and uapi removes what it omits. A
// radio without its path is not bound to its phy and stays down (uapi#238).
func TestAccWireless_importKeepsUnconfiguredOptions(t *testing.T) {
	m := newMockUAPI()
	defer m.Close()
	m.seedUnmanaged("/wireless/devices", "radio0", map[string]any{
		"type": "mac80211", "path": "platform/soc/18000000.wifi", "band": "2g", "channel": 1,
		"htmode": "HT40", "cell_density": 0, "legacy_rates": true, "macaddr": "02:00:00:00:01:00",
	})
	m.seedUnmanaged("/wireless/interfaces", "default_radio0", map[string]any{
		"device": "radio0", "network": "lan", "mode": "ap", "ssid": "home", "encryption": "psk2+ccmp",
		"key": "supersecret", "ieee80211r": true, "ft_over_ds": false, "ft_psk_generate_local": true,
		"mobility_domain": "4f57", "nasid": "ap1", "reassociation_deadline": 20000, "r0_key_lifetime": 10000,
		"r1_key_holder": "020000000100", "pmk_r1_push": true,
		"r0kh": []any{"02:00:00:00:02:00,ap2,0123456789abcdef0123456789abcdef"},
		"r1kh": []any{"02:00:00:00:02:00,020000000200,0123456789abcdef0123456789abcdef"},
	})
	cfg := func(channel, ssid string) string {
		return providerHCL(m.URL) + `
resource "uapi_wireless_device" "radio0" {
  id      = "radio0"
  type    = "mac80211"
  channel = ` + channel + `
}

resource "uapi_wireless_interface" "home" {
  id     = "default_radio0"
  device = ["radio0"]
  ssid   = "` + ssid + `"
  key    = "supersecret"
}`
	}
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{
			{
				Config:             cfg("1", "home"),
				ResourceName:       "uapi_wireless_device.radio0",
				ImportState:        true,
				ImportStateId:      "radio0",
				ImportStatePersist: true,
			},
			{
				Config:             cfg("1", "home"),
				ResourceName:       "uapi_wireless_interface.home",
				ImportState:        true,
				ImportStateId:      "default_radio0",
				ImportStatePersist: true,
			},
			{
				Config: cfg("6", "home2") + `

data "uapi_wireless_interface" "home" {
  id = uapi_wireless_interface.home.id
}`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("uapi_wireless_device.radio0", "path", "platform/soc/18000000.wifi"),
					m.checkStored("/wireless/devices", "radio0", "channel", float64(6)),
					m.checkStored("/wireless/devices", "radio0", "path", "platform/soc/18000000.wifi"),
					m.checkStored("/wireless/devices", "radio0", "legacy_rates", true),
					m.checkStored("/wireless/devices", "radio0", "macaddr", "02:00:00:00:01:00"),
					m.checkStored("/wireless/interfaces", "default_radio0", "ssid", "home2"),
					m.checkStored("/wireless/interfaces", "default_radio0", "encryption", "psk2+ccmp"),
					m.checkStored("/wireless/interfaces", "default_radio0", "ieee80211r", true),
					m.checkStored("/wireless/interfaces", "default_radio0", "ft_psk_generate_local", true),
					m.checkStored("/wireless/interfaces", "default_radio0", "mobility_domain", "4f57"),
					m.checkStored("/wireless/interfaces", "default_radio0", "nasid", "ap1"),
					m.checkStored("/wireless/interfaces", "default_radio0", "reassociation_deadline", float64(20000)),
					m.checkStored("/wireless/interfaces", "default_radio0", "r0_key_lifetime", float64(10000)),
					m.checkStored("/wireless/interfaces", "default_radio0", "r1_key_holder", "020000000100"),
					m.checkStored("/wireless/interfaces", "default_radio0", "pmk_r1_push", true),
					m.checkStored("/wireless/interfaces", "default_radio0", "r0kh", []any{"02:00:00:00:02:00,ap2,0123456789abcdef0123456789abcdef"}),
					m.checkStored("/wireless/interfaces", "default_radio0", "r1kh", []any{"02:00:00:00:02:00,020000000200,0123456789abcdef0123456789abcdef"}),
					resource.TestCheckResourceAttr("uapi_wireless_interface.home", "has_r0kh", "true"),
					resource.TestCheckResourceAttr("uapi_wireless_interface.home", "has_r1kh", "true"),
					resource.TestCheckNoResourceAttr("uapi_wireless_interface.home", "r0kh"),
					resource.TestCheckResourceAttr("data.uapi_wireless_interface.home", "has_r0kh", "true"),
					resource.TestCheckNoResourceAttr("data.uapi_wireless_interface.home", "r0kh"),
				),
			},
		},
	})
}

// channel is an integer-or-string union: a number 0-233 or the keyword `auto`
// (#39). The number may be written bare (an HCL number converts) or quoted,
// `auto` only quoted, and both must survive a round trip: the body sends a
// numeric value back as a number, so uapi's type-strict request keeps taking it.
func TestAccWirelessChannel(t *testing.T) {
	m := newMockUAPI()
	defer m.Close()
	cfg := func(channel string) string {
		return providerHCL(m.URL) + `
resource "uapi_wireless_device" "radio0" {
  id      = "radio0"
  type    = "mac80211"
  channel = ` + channel + `
}`
	}
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{
			{
				Config: cfg("6"),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("uapi_wireless_device.radio0", "channel", "6"),
					m.checkStored("/wireless/devices", "radio0", "channel", float64(6)),
				),
			},
			{
				Config: cfg(`"auto"`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("uapi_wireless_device.radio0", "channel", "auto"),
					m.checkStored("/wireless/devices", "radio0", "channel", "auto"),
				),
			},
			{
				Config: cfg("36"),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("uapi_wireless_device.radio0", "channel", "36"),
					m.checkStored("/wireless/devices", "radio0", "channel", float64(36)),
				),
			},
		},
	})
}

// An imported radio that LuCI set to `channel 'auto'` must keep it through an
// update that does not touch the channel: the read used to turn `auto` into
// null, the PUT then omitted the key, and uapi's diff_apply removed the option.
func TestAccWirelessChannel_importKeepsAuto(t *testing.T) {
	m := newMockUAPI()
	defer m.Close()
	m.seedUnmanaged("/wireless/devices", "radio0", map[string]any{
		"type": "mac80211", "channel": "auto", "band": "2g", "htmode": "HT20",
	})
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{
			{
				Config: providerHCL(m.URL) + `
resource "uapi_wireless_device" "radio0" {
  id     = "radio0"
  type   = "mac80211"
  htmode = "HT40"
}`,
				ResourceName:       "uapi_wireless_device.radio0",
				ImportState:        true,
				ImportStateId:      "radio0",
				ImportStatePersist: true,
				Check:              resource.TestCheckResourceAttr("uapi_wireless_device.radio0", "channel", "auto"),
			},
			{
				// The channel is not in the config; the PUT must still carry it.
				Config: providerHCL(m.URL) + `
resource "uapi_wireless_device" "radio0" {
  id     = "radio0"
  type   = "mac80211"
  htmode = "HT40"
}`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("uapi_wireless_device.radio0", "channel", "auto"),
					m.checkStored("/wireless/devices", "radio0", "channel", "auto"),
					m.checkStored("/wireless/devices", "radio0", "htmode", "HT40"),
				),
			},
		},
	})
}

// A network rule that falls back to main ahead of a VPN table is one section
// once suppress_prefixlength exists (#42): 0 ignores only the default route the
// lookup finds. LuCI's other match options ride along (tos, uidrange, ipproto,
// sport, dport).
func TestAccNetworkRule_suppressPrefixlength(t *testing.T) {
	m := newMockUAPI()
	defer m.Close()
	cfg := providerHCL(m.URL) + `
resource "uapi_network_rule" "vpn_fallback" {
  id                   = "vpn_fallback"
  src                  = "192.168.9.0/24"
  lookup               = 254
  suppress_prefixlength = 0
}`
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{
			{
				Config: cfg,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("uapi_network_rule.vpn_fallback", "suppress_prefixlength", "0"),
					m.checkStored("/network/rules", "vpn_fallback", "suppress_prefixlength", float64(0)),
				),
			},
			{
				Config: cfg,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
		},
	})
}

// The three odhcpd options that odhcpd.defaults writes into the stock lan must
// survive an apply on an imported section (#43): before uapi modelled them, the
// PUT removed them, and the router advertisements lost their managed flag.
func TestAccDhcpServer_importKeepsRaOptions(t *testing.T) {
	m := newMockUAPI()
	defer m.Close()
	m.seedUnmanaged("/dhcp/servers", "lan", map[string]any{
		"interface": "lan", "leasetime": "12h", "dhcpv4": "server",
		"ra_slaac": true, "ra_flags": []any{"managed-config", "other-config"},
	})
	cfg := func(leasetime string) string {
		return providerHCL(m.URL) + `
resource "uapi_dhcp_server" "lan" {
  id        = "lan"
  interface = "lan"
  leasetime = "` + leasetime + `"
}`
	}
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{
			{
				Config:             cfg("12h"),
				ResourceName:       "uapi_dhcp_server.lan",
				ImportState:        true,
				ImportStateId:      "lan",
				ImportStatePersist: true,
			},
			{
				// Only the leasetime changes; the three options are not in the
				// config, so they ride on the state into the PUT.
				Config: cfg("24h"),
				Check: resource.ComposeAggregateTestCheckFunc(
					m.checkStored("/dhcp/servers", "lan", "leasetime", "24h"),
					m.checkStored("/dhcp/servers", "lan", "dhcpv4", "server"),
					m.checkStored("/dhcp/servers", "lan", "ra_slaac", true),
					m.checkStored("/dhcp/servers", "lan", "ra_flags", []any{"managed-config", "other-config"}),
				),
			},
			{
				Config: cfg("24h"),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
		},
	})
}

// A peer without allowed_ips is valid since uapi made the field optional (#44):
// wg sets such a peer with none.
func TestAccWireguardPeer_noAllowedIps(t *testing.T) {
	m := newMockUAPI()
	defer m.Close()
	cfg := providerHCL(m.URL) + `
resource "uapi_network_wireguard_peer" "p" {
  interface  = "wg0"
  public_key = "xS2is7dJlXKtWgCEUoKZwqVfhSSyMtdBNk+SxCdEK2k="
}`
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{
			{
				Config: cfg,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("uapi_network_wireguard_peer.p", "allowed_ips.#", "0"),
					resource.TestCheckNoResourceAttr("uapi_network_wireguard_peer.p", "allowed_ips.0"),
				),
			},
			{
				Config: cfg,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
		},
	})
}

// The wireguard peer runtime is observed kernel state (#46): the data source
// exposes it, and a change to it never feeds a plan diff of the resource. A
// missing runtime (uapi did not read the kernel) reads as all null, never as
// in_kernel false.
func TestAccWireguardPeerRuntime(t *testing.T) {
	m := newMockUAPI()
	defer m.Close()
	m.wgPeerRuntime = map[string]any{
		"in_kernel": true, "endpoint": "192.0.2.1:51820",
		"allowed_ips": []any{"10.0.0.0/24"}, "persistent_keepalive": 25,
		"latest_handshake": 1893456000, "rx_bytes": 1000, "tx_bytes": 2000,
	}
	cfg := `
resource "uapi_network_wireguard_peer" "p" {
  interface   = "wg0"
  public_key  = "xS2is7dJlXKtWgCEUoKZwqVfhSSyMtdBNk+SxCdEK2k="
  allowed_ips = ["10.0.0.0/24"]
}

data "uapi_network_wireguard_peer" "p" {
  id = uapi_network_wireguard_peer.p.id
}`
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{
			{
				Config: providerHCL(m.URL) + cfg,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("data.uapi_network_wireguard_peer.p", "runtime.in_kernel", "true"),
					resource.TestCheckResourceAttr("data.uapi_network_wireguard_peer.p", "runtime.endpoint", "192.0.2.1:51820"),
					resource.TestCheckResourceAttr("data.uapi_network_wireguard_peer.p", "runtime.allowed_ips.0", "10.0.0.0/24"),
					resource.TestCheckResourceAttr("data.uapi_network_wireguard_peer.p", "runtime.rx_bytes", "1000"),
					resource.TestCheckResourceAttr("data.uapi_network_wireguard_peer.p", "runtime.persistent_keepalive", "25"),
				),
			},
			{
				// The counters moved; the resource's plan must stay empty.
				PreConfig: func() {
					m.wgPeerRuntime = map[string]any{
						"in_kernel": true, "endpoint": "192.0.2.2:51820",
						"allowed_ips": []any{"10.0.0.0/24"}, "persistent_keepalive": 25,
						"latest_handshake": 1893457000, "rx_bytes": 9999, "tx_bytes": 8888,
					}
				},
				Config: providerHCL(m.URL) + cfg,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("data.uapi_network_wireguard_peer.p", "runtime.rx_bytes", "9999"),
					resource.TestCheckResourceAttr("data.uapi_network_wireguard_peer.p", "runtime.endpoint", "192.0.2.2:51820"),
				),
			},
			{
				// uapi did not read the kernel: every field reads null, and
				// in_kernel is not false.
				PreConfig: func() { m.wgPeerRuntime = nil },
				Config:    providerHCL(m.URL) + cfg,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckNoResourceAttr("data.uapi_network_wireguard_peer.p", "runtime.in_kernel"),
					resource.TestCheckNoResourceAttr("data.uapi_network_wireguard_peer.p", "runtime.rx_bytes"),
				),
			},
		},
	})
}

// The kernel peers collection lists the peers the kernel holds that no uci
// section claims (#46).
func TestAccWireguardKernelPeers(t *testing.T) {
	m := newMockUAPI()
	defer m.Close()
	m.kernelPeers = []map[string]any{{
		"id": "a1b2c3d4e5f6", "interface": "wg0",
		"public_key": "yS2is7dJlXKtWgCEUoKZwqVfhSSyMtdBNk+SxCdEK2k=",
		"endpoint":   "192.0.2.9:51820", "allowed_ips": []any{"10.9.0.0/24"},
		"persistent_keepalive": 0, "latest_handshake": 1893456000,
		"rx_bytes": 111, "tx_bytes": 222,
	}}
	cfg := providerHCL(m.URL) + `
data "uapi_wireguard_kernel_peers" "all" {}`
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{
			{
				Config: cfg,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("data.uapi_wireguard_kernel_peers.all", "peers.#", "1"),
					resource.TestCheckResourceAttr("data.uapi_wireguard_kernel_peers.all", "peers.0.id", "a1b2c3d4e5f6"),
					resource.TestCheckResourceAttr("data.uapi_wireguard_kernel_peers.all", "peers.0.interface", "wg0"),
					resource.TestCheckResourceAttr("data.uapi_wireguard_kernel_peers.all", "peers.0.allowed_ips.0", "10.9.0.0/24"),
					resource.TestCheckResourceAttr("data.uapi_wireguard_kernel_peers.all", "peers.0.rx_bytes", "111"),
					resource.TestCheckResourceAttr("data.uapi_wireguard_kernel_peers.all", "unread_interfaces.#", "0"),
				),
			},
			{
				// uapi 3.5.0 names the up interfaces whose kernel it could not
				// read (#380): their peers are missing from the list, not absent
				// from the kernel.
				PreConfig: func() { m.kernelUnread = "wg1,wg2" },
				Config:    cfg,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("data.uapi_wireguard_kernel_peers.all", "unread_interfaces.#", "2"),
					resource.TestCheckResourceAttr("data.uapi_wireguard_kernel_peers.all", "unread_interfaces.0", "wg1"),
					resource.TestCheckResourceAttr("data.uapi_wireguard_kernel_peers.all", "unread_interfaces.1", "wg2"),
				),
			},
		},
	})
}

// The wireless resources update with a merge PATCH (#40): Terraform owns the
// modelled footprint, and a uci option that the resource does not model and
// that another tool wrote survives the update, where a PUT removed it.
func TestAccWireless_mergePatch(t *testing.T) {
	m := newMockUAPI()
	defer m.Close()
	m.seedUnmanaged("/wireless/devices", "radio0", map[string]any{
		"type": "mac80211", "band": "2g", "channel": 1, "htmode": "HT20",
		"num_global_macaddr": "2", // unmodelled: another tool wrote it
	})
	cfg := func(htmode string) string {
		return providerHCL(m.URL) + `
resource "uapi_wireless_device" "radio0" {
  id     = "radio0"
  type   = "mac80211"
  htmode = "` + htmode + `"
}`
	}
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{
			{
				Config:             cfg("HT20"),
				ResourceName:       "uapi_wireless_device.radio0",
				ImportState:        true,
				ImportStateId:      "radio0",
				ImportStatePersist: true,
			},
			{
				// The update is a merge PATCH: num_global_macaddr is not in the
				// model, so the delta never names it and it survives.
				Config: cfg("HT40"),
				Check: resource.ComposeAggregateTestCheckFunc(
					m.checkStored("/wireless/devices", "radio0", "htmode", "HT40"),
					m.checkStored("/wireless/devices", "radio0", "num_global_macaddr", "2"),
				),
			},
			{
				Config: cfg("HT40"),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
		},
	})
}

// Same contract on the interface, where an unmodelled 802.11v option that LuCI
// wrote must survive an ssid change.
func TestAccWirelessInterface_mergePatch(t *testing.T) {
	m := newMockUAPI()
	defer m.Close()
	m.seedUnmanaged("/wireless/interfaces", "wlan0", map[string]any{
		"device": "radio0", "mode": "ap", "ssid": "home", "encryption": "psk2+ccmp",
		"key": "supersecret", "bss_transition": "1", // unmodelled: LuCI's 802.11v
	})
	cfg := func(ssid string) string {
		return providerHCL(m.URL) + `
resource "uapi_wireless_interface" "wlan0" {
  id        = "wlan0"
  device    = ["radio0"]
  ssid      = "` + ssid + `"
  encryption = "psk2+ccmp"
  key       = "supersecret"
}`
	}
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{
			{
				Config:             cfg("home"),
				ResourceName:       "uapi_wireless_interface.wlan0",
				ImportState:        true,
				ImportStateId:      "wlan0",
				ImportStatePersist: true,
			},
			{
				Config: cfg("away"),
				Check: resource.ComposeAggregateTestCheckFunc(
					m.checkStored("/wireless/interfaces", "wlan0", "ssid", "away"),
					m.checkStored("/wireless/interfaces", "wlan0", "bss_transition", "1"),
				),
			},
			{
				Config: cfg("away"),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
		},
	})
}

func TestAccSystem_singleton(t *testing.T) {
	m := newMockUAPI()
	defer m.Close()
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{
			{
				Config: providerHCL(m.URL) + `
resource "uapi_system" "this" {
  hostname = "edge"
}`,
				Check: resource.TestCheckResourceAttr("uapi_system.this", "hostname", "edge"),
			},
			{
				Config: providerHCL(m.URL) + `
resource "uapi_system" "this" {
  hostname = "edge2"
}`,
				Check: resource.TestCheckResourceAttr("uapi_system.this", "hostname", "edge2"),
			},
		},
	})
}

func TestAccUnboundSrv_singletonLists(t *testing.T) {
	m := newMockUAPI()
	defer m.Close()
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{
			{
				Config: providerHCL(m.URL) + `
resource "uapi_unbound_srv" "this" {
  interface_bind = ["127.0.0.1@5353"]
  srv_line       = ["do-ip6: no"]
}`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("uapi_unbound_srv.this", "interface_bind.0", "127.0.0.1@5353"),
					resource.TestCheckResourceAttr("uapi_unbound_srv.this", "srv_line.0", "do-ip6: no"),
				),
			},
			{
				Config: providerHCL(m.URL) + `
resource "uapi_unbound_srv" "this" {
  interface_bind = ["127.0.0.1@5353", "::1@5353"]
  srv_line       = ["do-ip6: no"]
}`,
				Check: resource.TestCheckResourceAttr("uapi_unbound_srv.this", "interface_bind.1", "::1@5353"),
			},
		},
	})
}

// TestAccSettableID covers the 2.2.0 settable id: a chosen id becomes the
// section name, and changing it forces replacement (create-only).
func TestAccSettableID(t *testing.T) {
	m := newMockUAPI()
	defer m.Close()
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{
			{
				Config: providerHCL(m.URL) + `
resource "uapi_dhcp_host" "h" {
  id = "myhost"
  ip = "192.168.9.5"
}`,
				Check: resource.TestCheckResourceAttr("uapi_dhcp_host.h", "id", "myhost"),
			},
			{
				Config: providerHCL(m.URL) + `
resource "uapi_dhcp_host" "h" {
  id = "myhost2"
  ip = "192.168.9.5"
}`,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("uapi_dhcp_host.h", plancheck.ResourceActionDestroyBeforeCreate),
					},
				},
				Check: resource.TestCheckResourceAttr("uapi_dhcp_host.h", "id", "myhost2"),
			},
		},
	})
}

// TestAccClearOnOmit covers the 2.2.3 spec-driven clear-on-omit: netmask/gateway
// are plain Optional, so removing them from config clears them (an in-place update
// that converges), instead of Optional+Computed stickiness hiding the omission.
func TestAccClearOnOmit(t *testing.T) {
	m := newMockUAPI()
	defer m.Close()
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{
			{
				Config: providerHCL(m.URL) + `
resource "uapi_network_interface" "clr" {
  id      = "clearif"
  proto   = "static"
  ipaddrs = ["192.168.50.1"]
  netmask = "255.255.255.0"
  gateway = "192.168.50.254"
}`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("uapi_network_interface.clr", "netmask", "255.255.255.0"),
					resource.TestCheckResourceAttr("uapi_network_interface.clr", "gateway", "192.168.50.254"),
				),
			},
			{
				// Drop netmask + gateway: in-place update that clears them, NOT sticky.
				Config: providerHCL(m.URL) + `
resource "uapi_network_interface" "clr" {
  id     = "clearif"
  proto  = "static"
  ipaddrs = ["192.168.50.1"]
}`,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("uapi_network_interface.clr", plancheck.ResourceActionUpdate),
					},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckNoResourceAttr("uapi_network_interface.clr", "netmask"),
					resource.TestCheckNoResourceAttr("uapi_network_interface.clr", "gateway"),
					// ipaddr is not clear-on-omit (not flagged): it must survive.
					resource.TestCheckResourceAttr("uapi_network_interface.clr", "ipaddr", "192.168.50.1"),
				),
			},
		},
	})
}

// instance of dhcp/hosts, dhcp/domains and dhcp/cnames is clear-on-omit as of uapi 4.1.0:
// removing it from the configuration must leave it out of the PUT, so uapi removes it.
func TestAccDhcpInstanceClearOnOmit(t *testing.T) {
	m := newMockUAPI()
	defer m.Close()
	cfg := func(instance string) string {
		return providerHCL(m.URL) + fmt.Sprintf(`
resource "uapi_dhcp_host" "h" {
  id       = "clrhost"
  ip       = "192.168.9.20"
  macs     = ["02:00:00:00:00:20"]
  %[1]s
}
resource "uapi_dhcp_domain" "d" {
  id       = "clrdomain"
  name     = "clr.lan"
  ip       = "192.168.9.21"
  %[1]s
}
resource "uapi_dhcp_cname" "c" {
  id       = "clrcname"
  cname    = "alias.lan"
  target   = "clr.lan"
  %[1]s
}`, instance)
	}
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{
			{
				Config: cfg(`instance = "lan_dns"`),
				Check: resource.ComposeAggregateTestCheckFunc(
					m.checkStored("/dhcp/hosts", "clrhost", "instance", "lan_dns"),
					m.checkStored("/dhcp/domains", "clrdomain", "instance", "lan_dns"),
					m.checkStored("/dhcp/cnames", "clrcname", "instance", "lan_dns"),
				),
			},
			{
				Config: cfg(""),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("uapi_dhcp_host.h", plancheck.ResourceActionUpdate),
						plancheck.ExpectResourceAction("uapi_dhcp_domain.d", plancheck.ResourceActionUpdate),
						plancheck.ExpectResourceAction("uapi_dhcp_cname.c", plancheck.ResourceActionUpdate),
					},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckNoResourceAttr("uapi_dhcp_host.h", "instance"),
					resource.TestCheckNoResourceAttr("uapi_dhcp_domain.d", "instance"),
					resource.TestCheckNoResourceAttr("uapi_dhcp_cname.c", "instance"),
					m.checkStored("/dhcp/hosts", "clrhost", "instance", nil),
					m.checkStored("/dhcp/domains", "clrdomain", "instance", nil),
					m.checkStored("/dhcp/cnames", "clrcname", "instance", nil),
				),
			},
		},
	})
}

// Renumbering an interface must not fail the apply. `ipaddr` is derived by uapi
// from the first `ipaddrs` entry, so a plan that carries the prior `ipaddr`
// forward while `ipaddrs` changes ends in "Provider produced inconsistent result
// after apply" (issue #21, reported against 2.4.0). 3.0.0 made `ipaddr`
// response-only, emitted as a bare Computed attribute with no
// UseStateForUnknown, so it plans as unknown and any post-apply value satisfies
// it. Retiring the mirrored-pair machinery deleted the three tests that covered
// this, so the scenario went uncovered even though the behaviour is what
// changed: this asserts the outcome the issue reported, not the mechanism.
func TestAccNetworkInterface_renumberDoesNotFailApply(t *testing.T) {
	m := newMockUAPI()
	defer m.Close()
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{
			{
				Config: providerHCL(m.URL) + `
resource "uapi_network_interface" "renum" {
  id      = "renumif"
  proto   = "static"
  ipaddrs = ["192.0.2.4"]
  netmask = "255.255.255.0"
}`,
				Check: resource.TestCheckResourceAttr("uapi_network_interface.renum", "ipaddr", "192.0.2.4"),
			},
			{
				Config: providerHCL(m.URL) + `
resource "uapi_network_interface" "renum" {
  id      = "renumif"
  proto   = "static"
  ipaddrs = ["192.0.2.1"]
  netmask = "255.255.255.0"
}`,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("uapi_network_interface.renum", plancheck.ResourceActionUpdate),
					},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("uapi_network_interface.renum", "ipaddrs.0", "192.0.2.1"),
					// The derived view has to follow the list, not the prior state.
					resource.TestCheckResourceAttr("uapi_network_interface.renum", "ipaddr", "192.0.2.1"),
				),
			},
		},
	})
}

const wgTestKey = "4TMrf9VJAdq0+HDQRFG9uuRYXTtMmu6PrCwpaomeICk="

// A proto switch must apply with the attributes of the old proto removed from
// the configuration. They are Optional+Computed, so UseStateForUnknown kept
// their prior values, the PUT sent them, and uapi >= 3.2.0 refused it with 422
// (#32). The plan after each step must be empty.
func TestAccNetworkInterface_protoSwitch(t *testing.T) {
	providerCfg, closer := accTarget(t)
	defer closer()
	const n = "uapi_network_interface.sw"
	iface := func(body string) string {
		return providerCfg + "resource \"uapi_network_interface\" \"sw\" {\n  id = \"uapiacc_sw\"\n" + body + "}\n"
	}
	inPlace := resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
		plancheck.ExpectResourceAction(n, plancheck.ResourceActionUpdate),
	}}
	static := `  proto   = "static"
  ipaddrs = ["192.0.2.10"]
`
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{
			{
				Config: iface(`  proto    = "static"
  ipaddrs  = ["192.0.2.10"]
  ip6addrs = ["2001:db8:32::10/64"]
  netmask  = "255.255.255.0"
`),
				Check: resource.TestCheckResourceAttr(n, "ip6addrs.0", "2001:db8:32::10/64"),
			},
			{
				Config: iface(`  proto    = "dhcp"
  hostname = "uapiacc-sw"
  clientid = "01020000003201"
  peerdns  = false
`),
				ConfigPlanChecks: inPlace,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(n, "hostname", "uapiacc-sw"),
					resource.TestCheckNoResourceAttr(n, "ipaddrs.#"),
					resource.TestCheckNoResourceAttr(n, "ip6addrs.#"),
					resource.TestCheckNoResourceAttr(n, "netmask"),
				),
			},
			{
				Config:           iface(static),
				ConfigPlanChecks: inPlace,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(n, "ipaddrs.0", "192.0.2.10"),
					resource.TestCheckNoResourceAttr(n, "hostname"),
					resource.TestCheckNoResourceAttr(n, "clientid"),
					resource.TestCheckNoResourceAttr(n, "peerdns"),
				),
			},
			{
				Config: iface(fmt.Sprintf(`  proto       = "wireguard"
  private_key = %q
  listen_port = 51998
  addresses   = ["10.32.0.1/24"]
`, wgTestKey)),
				ConfigPlanChecks: inPlace,
				Check:            resource.TestCheckResourceAttr(n, "listen_port", "51998"),
			},
			{
				Config:           iface(static),
				ConfigPlanChecks: inPlace,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckNoResourceAttr(n, "addresses.#"),
					resource.TestCheckNoResourceAttr(n, "listen_port"),
					resource.TestCheckNoResourceAttr(n, "nohostroute"),
				),
			},
		},
	})
}

// Proto openvpn of uapi 4.0: a write-only secret keeps its stored value when the
// configuration drops it, and "" removes it; a clear-on-omit integer and a list
// field round-trip; a switch away from openvpn removes its fields. The tunnel
// stays disabled, so netifd never runs it on a live target.
func TestAccNetworkInterface_openvpn(t *testing.T) {
	providerCfg, closer := accTarget(t)
	defer closer()
	const n = "uapi_network_interface.ovpn"
	iface := func(body string) string {
		return providerCfg + "resource \"uapi_network_interface\" \"ovpn\" {\n  id           = \"uapiacc_ovpn\"\n  disabled     = true\n  defaultroute = false\n" + body + "}\n"
	}
	tunnel := `  proto        = "openvpn"
  client       = true
  dev          = "tun9"
  ovpnproto    = "udp"
  remote       = ["192.0.2.1 1194"]
  data_ciphers = ["AES-256-GCM:CHACHA20-POLY1305"]
  username     = "uapiacc"
`
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{
			{
				Config: iface(tunnel + `  lport    = 1195
  key      = "/etc/openvpn/uapiacc.key"
  password = "uapiacc-secret"
`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(n, "has_key", "true"),
					resource.TestCheckResourceAttr(n, "has_password", "true"),
					resource.TestCheckResourceAttr(n, "key", "/etc/openvpn/uapiacc.key"),
					resource.TestCheckResourceAttr(n, "remote.0", "192.0.2.1 1194"),
					resource.TestCheckResourceAttr(n, "data_ciphers.#", "1"),
					resource.TestCheckResourceAttr(n, "lport", "1195"),
					resource.TestCheckResourceAttr(n, "username", "uapiacc"),
				),
			},
			{
				// Dropped from the configuration: the integer clears, the secrets stay.
				Config: iface(tunnel),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckNoResourceAttr(n, "lport"),
					resource.TestCheckNoResourceAttr(n, "key"),
					resource.TestCheckResourceAttr(n, "has_key", "true"),
					resource.TestCheckResourceAttr(n, "has_password", "true"),
				),
			},
			{
				Config: iface(tunnel + `  key      = ""
  password = ""
`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(n, "has_key", "false"),
					resource.TestCheckResourceAttr(n, "has_password", "false"),
				),
			},
			{
				Config: iface(`  proto   = "static"
  ipaddrs = ["192.0.2.30"]
  netmask = "255.255.255.0"
`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckNoResourceAttr(n, "remote.#"),
					resource.TestCheckNoResourceAttr(n, "username"),
					resource.TestCheckNoResourceAttr(n, "client"),
					resource.TestCheckResourceAttr(n, "has_key", "false"),
				),
			},
		},
	})
}

// uapi 4.0 models the login of pppoe, ppp and wwan, and a proto switch removes
// it unless the write sends it. The interface stays disabled.
func TestAccNetworkInterface_pppLogin(t *testing.T) {
	providerCfg, closer := accTarget(t)
	defer closer()
	const n = "uapi_network_interface.ppp"
	iface := func(body string) string {
		return providerCfg + "resource \"uapi_network_interface\" \"ppp\" {\n  id       = \"uapiacc_ppp\"\n  disabled = true\n" + body + "}\n"
	}
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{
			{
				Config: iface(`  proto    = "pppoe"
  username = "uapiacc"
  password = "uapiacc-secret"
`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(n, "username", "uapiacc"),
					resource.TestCheckResourceAttr(n, "has_password", "true"),
				),
			},
			{
				Config: iface(`  proto = "dhcp"
`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckNoResourceAttr(n, "username"),
					resource.TestCheckResourceAttr(n, "has_password", "false"),
				),
			},
			{
				// The switch back stores no login: the switch away removed it.
				Config: iface(`  proto = "pppoe"
`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckNoResourceAttr(n, "username"),
					resource.TestCheckResourceAttr(n, "has_password", "false"),
				),
			},
		},
	})
}

// The options that netifd reads for every proto must apply on each proto and
// survive a switch. Before uapi 3.2.0 some protos dropped them behind a 200, and
// uapi stored ip6hint only on dhcpv6, so a static interface failed the apply
// with an inconsistent result (#31).
func TestAccNetworkInterface_coreOptions(t *testing.T) {
	providerCfg, closer := accTarget(t)
	defer closer()
	const n = "uapi_network_interface.core"
	iface := func(body string) string {
		return providerCfg + `resource "uapi_network_interface" "core" {
  id           = "uapiacc_core"
  metric       = 20
  ip4table     = "100"
  ip6table     = "100"
  defaultroute = false
  delegate     = false
  ip6assign    = 64
  ip6hint      = "1"
  ip6class     = ["local"]
  ip6weight    = 10
` + body + "}\n"
	}
	core := resource.ComposeAggregateTestCheckFunc(
		resource.TestCheckResourceAttr(n, "metric", "20"),
		resource.TestCheckResourceAttr(n, "ip4table", "100"),
		resource.TestCheckResourceAttr(n, "ip6table", "100"),
		resource.TestCheckResourceAttr(n, "defaultroute", "false"),
		resource.TestCheckResourceAttr(n, "delegate", "false"),
		resource.TestCheckResourceAttr(n, "ip6assign", "64"),
		resource.TestCheckResourceAttr(n, "ip6hint", "1"),
		resource.TestCheckResourceAttr(n, "ip6class.0", "local"),
		resource.TestCheckResourceAttr(n, "ip6weight", "10"),
	)
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{
			{
				Config: iface(`  proto   = "static"
  ipaddrs = ["192.0.2.11"]
`),
				Check: core,
			},
			{
				Config: iface(`  proto        = "dhcpv6"
  sourcefilter = false
  reqprefix    = "2001:db8::/56"
  reqaddress   = "try"
  clientid     = "00030001020000003202"
`),
				Check: resource.ComposeAggregateTestCheckFunc(core,
					resource.TestCheckResourceAttr(n, "sourcefilter", "false"),
					resource.TestCheckResourceAttr(n, "reqprefix", "2001:db8::/56"),
					resource.TestCheckNoResourceAttr(n, "ipaddrs.#"),
				),
			},
			{
				Config: iface(`  proto          = "dhcp"
  broadcast_flag = true
`),
				Check: resource.ComposeAggregateTestCheckFunc(core,
					resource.TestCheckResourceAttr(n, "broadcast_flag", "true"),
					resource.TestCheckNoResourceAttr(n, "broadcast"),
					resource.TestCheckNoResourceAttr(n, "sourcefilter"),
					resource.TestCheckNoResourceAttr(n, "reqprefix"),
				),
			},
		},
	})
}

// A value for an attribute that the proto does not take fails the plan, before
// uapi can refuse the apply.
func TestAccNetworkInterface_scopeRefusedAtPlan(t *testing.T) {
	providerCfg, closer := accTarget(t)
	defer closer()
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{{
			Config: providerCfg + `
resource "uapi_network_interface" "bad" {
  id       = "uapiacc_bad"
  proto    = "static"
  ipaddrs  = ["192.0.2.12"]
  hostname = "uapiacc-bad"
  dns      = []
}`,
			ExpectError: regexp.MustCompile(`proto "static" does not take hostname`),
		}},
	})
}

// When the proto is unknown at plan time, no prior value is safe to send: the
// scoped attributes plan as unknown, so the PUT leaves out the static address
// that a switch to dhcp would have carried.
func TestAccNetworkInterface_unknownProto(t *testing.T) {
	providerCfg, closer := accTarget(t)
	defer closer()
	cfg := func(proto, addrs string) string {
		return providerCfg + fmt.Sprintf(`
resource "terraform_data" "proto" {
  input = %q
}

resource "uapi_network_interface" "u" {
  id    = "uapiacc_unk"
  proto = terraform_data.proto.output
%s}
`, proto, addrs)
	}
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{
			{
				Config: cfg("static", "  ipaddrs = [\"192.0.2.13\"]\n"),
				Check:  resource.TestCheckResourceAttr("uapi_network_interface.u", "ipaddrs.0", "192.0.2.13"),
			},
			{
				Config: cfg("dhcp", ""),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("uapi_network_interface.u", "proto", "dhcp"),
					resource.TestCheckNoResourceAttr("uapi_network_interface.u", "ipaddrs.#"),
				),
			},
		},
	})
}

// ip6prefix is a list as of uapi 3.2.0 (#34). uapi stores one prefix as a uci
// option and several as a uci list, and reads both as an array, so the import
// step reads back the scalar that the second step stored.
func TestAccNetworkInterface_ip6prefixList(t *testing.T) {
	providerCfg, closer := accTarget(t)
	defer closer()
	const n = "uapi_network_interface.p6"
	iface := func(prefix string) string {
		return providerCfg + fmt.Sprintf(`resource "uapi_network_interface" "p6" {
  id       = "uapiacc_p6"
  proto    = "static"
  ip6addrs = ["2001:db8:34::1/64"]
%s}
`, prefix)
	}
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{
			{
				Config: iface(`  ip6prefix = ["2001:db8:340::/48", "2001:db8:341::/48"]` + "\n"),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(n, "ip6prefix.#", "2"),
					resource.TestCheckResourceAttr(n, "ip6prefix.0", "2001:db8:340::/48"),
					resource.TestCheckResourceAttr(n, "ip6prefix.1", "2001:db8:341::/48"),
				),
			},
			{
				Config: iface(`  ip6prefix = ["2001:db8:340::/48"]` + "\n"),
				Check:  resource.TestCheckResourceAttr(n, "ip6prefix.#", "1"),
			},
			{
				ResourceName:      n,
				ImportState:       true,
				ImportStateVerify: true,
			},
			{
				Config: iface(""),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(n, plancheck.ResourceActionUpdate),
				}},
				Check: resource.TestCheckNoResourceAttr(n, "ip6prefix.#"),
			},
		},
	})
}

// An interface on a proto that uapi does not model, such as a 6in4 tunnel that
// LuCI created, imports and updates (#35). uapi refuses a PUT there, and a PUT
// would drop the options of the proto's handler, so an update is a merge PATCH
// of the changes. A switch to a modelled proto is a PUT, which replaces them.
// An update that keeps the proto is a merge PATCH, so the uci options that uapi
// does not model survive, such as a pppoe login and service that LuCI wrote. A
// PUT removed them, and the wan lost its PPPoE session with nothing in the plan.
// A proto switch stays a PUT, which removes them.
func TestAccNetworkInterface_sameProtoKeepsUnmodelledOptions(t *testing.T) {
	m := newMockUAPI()
	defer m.Close()
	m.seedUnmanaged("/network/interfaces", "wan", map[string]any{
		"proto": "pppoe", "device": "eth1", "service": "isp", "ac": "isp-ac",
	})
	const n = "uapi_network_interface.wan"
	wan := func(body string) string {
		return providerHCL(m.URL) + "resource \"uapi_network_interface\" \"wan\" {\n  id     = \"wan\"\n  device = \"eth1\"\n" + body + "}\n"
	}
	stored := func(key string, want any) resource.TestCheckFunc {
		return m.checkStored("/network/interfaces", "wan", key, want)
	}
	inPlace := resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
		plancheck.ExpectResourceAction(n, plancheck.ResourceActionUpdate),
	}}
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{
			{
				Config:             wan("  proto = \"pppoe\"\n"),
				ResourceName:       n,
				ImportState:        true,
				ImportStateId:      "wan",
				ImportStatePersist: true,
			},
			{
				Config:           wan("  proto = \"pppoe\"\n  mtu   = 1492\n"),
				ConfigPlanChecks: inPlace,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(n, "mtu", "1492"),
					stored("service", "isp"),
					stored("ac", "isp-ac"),
				),
			},
			{
				Config:           wan("  proto = \"dhcp\"\n"),
				ConfigPlanChecks: inPlace,
				Check: resource.ComposeAggregateTestCheckFunc(
					stored("proto", "dhcp"),
					stored("service", nil),
					stored("ac", nil),
				),
			},
		},
	})
}

func TestAccNetworkInterface_unmodelledProto(t *testing.T) {
	m := newMockUAPI()
	defer m.Close()
	m.seedUnmanaged("/network/interfaces", "t6in4", map[string]any{
		"proto": "6in4", "peeraddr": "192.0.2.1", "ip6prefix": []any{"2001:db8:46::/48"},
	})
	const n = "uapi_network_interface.tun"
	tun := func(body string) string {
		return providerHCL(m.URL) + "resource \"uapi_network_interface\" \"tun\" {\n  id = \"t6in4\"\n" + body + "}\n"
	}
	stored := func(key string, want any) resource.TestCheckFunc {
		return m.checkStored("/network/interfaces", "t6in4", key, want)
	}
	inPlace := resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
		plancheck.ExpectResourceAction(n, plancheck.ResourceActionUpdate),
	}}
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{
			{
				Config: tun(`  proto     = "6in4"
  ip6prefix = ["2001:db8:46::/48"]
`),
				ResourceName:       n,
				ImportState:        true,
				ImportStateId:      "t6in4",
				ImportStatePersist: true,
			},
			{
				Config: tun(`  proto     = "6in4"
  ip6prefix = ["2001:db8:46::/48"]
  mtu       = 1400
`),
				ConfigPlanChecks: inPlace,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(n, "mtu", "1400"),
					stored("peeraddr", "192.0.2.1"),
				),
			},
			{
				Config: tun(`  proto = "6in4"
  mtu   = 1400
`),
				ConfigPlanChecks: inPlace,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckNoResourceAttr(n, "ip6prefix.#"),
					stored("ip6prefix", nil),
					stored("peeraddr", "192.0.2.1"),
				),
			},
			{
				Config: tun(`  proto   = "static"
  ipaddrs = ["192.0.2.46"]
`),
				ConfigPlanChecks: inPlace,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(n, "proto", "static"),
					stored("peeraddr", nil),
				),
			},
		},
	})
}

// TestAccCreateCollisionHint covers the N2 UX: a create whose id collides with an
// existing section returns 422 (validation_failed + conflict field), and writeErr
// surfaces an actionable "terraform import" hint rather than a bare error.
func TestAccCreateCollisionHint(t *testing.T) {
	m := newMockUAPI()
	defer m.Close()
	m.seedUnmanaged("/network/interfaces", "collide0", map[string]any{"proto": "static"})
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{{
			Config: providerHCL(m.URL) + `
resource "uapi_network_interface" "dup" {
  id    = "collide0"
  proto = "static"
}`,
			ExpectError: regexp.MustCompile("terraform import"),
		}},
	})
}

// TestAccDhcpHostDNSOnly covers the 2.2.0 relaxation: ip is no longer required, so
// a host can be a DNS-only reservation (macs + name, no static lease). Before 2.2.0
// the schema marked ip required and this config failed at plan.
func TestAccDhcpHostDNSOnly(t *testing.T) {
	m := newMockUAPI()
	defer m.Close()
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{{
			Config: providerHCL(m.URL) + `
resource "uapi_dhcp_host" "dnsonly" {
  id   = "dnsonly"
  name = "printer"
  macs = ["02:00:00:00:00:99"]
}`,
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr("uapi_dhcp_host.dnsonly", "name", "printer"),
				resource.TestCheckResourceAttr("uapi_dhcp_host.dnsonly", "macs.0", "02:00:00:00:00:99"),
				resource.TestCheckNoResourceAttr("uapi_dhcp_host.dnsonly", "ip"),
			),
		}},
	})
}

// TestAccAdoptKeepsName is the P1 lockout regression: importing a pre-existing
// *named* section keeps its name (uapi >= 2.2.0 adopt-keep-name), so config with
// the same id reconciles with no replace. Before the fix this needed a ULID and
// then wanted a destroy+recreate.
func TestAccAdoptKeepsName(t *testing.T) {
	m := newMockUAPI()
	defer m.Close()
	m.seedUnmanaged("/dhcp/hosts", "printer", map[string]any{"ip": "192.168.9.9"})
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{
			{
				Config: providerHCL(m.URL) + `
resource "uapi_dhcp_host" "printer" {
  id = "printer"
  ip = "192.168.9.9"
}`,
				ResourceName:       "uapi_dhcp_host.printer",
				ImportState:        true,
				ImportStateId:      "printer",
				ImportStatePersist: true,
				ImportStateCheck: func(states []*terraform.InstanceState) error {
					if states[0].ID != "printer" {
						return fmt.Errorf("adopt-keep-name: id should stay \"printer\", got %q", states[0].ID)
					}
					return nil
				},
			},
			{
				Config: providerHCL(m.URL) + `
resource "uapi_dhcp_host" "printer" {
  id = "printer"
  ip = "192.168.9.9"
}`,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
		},
	})
}

func TestAccFirewallZone_importAdopt(t *testing.T) {
	m := newMockUAPI()
	defer m.Close()
	// Pre-existing anonymous section; import should adopt it (new managed id).
	m.seedUnmanaged("/firewall/zones", "cfg0a1b", map[string]any{"name": "legacy", "input": "DROP"})
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{{
			Config: providerHCL(m.URL) + `
resource "uapi_firewall_zone" "legacy" {
  name = "legacy"
}`,
			ResourceName:       "uapi_firewall_zone.legacy",
			ImportState:        true,
			ImportStateId:      "cfg0a1b",
			ImportStatePersist: true,
			ImportStateCheck: func(states []*terraform.InstanceState) error {
				if len(states) != 1 {
					return fmt.Errorf("expected 1 state, got %d", len(states))
				}
				s := states[0]
				if s.Attributes["managed"] != "true" {
					return fmt.Errorf("adopted section should be managed, got %q", s.Attributes["managed"])
				}
				if s.ID == "cfg0a1b" {
					return fmt.Errorf("adopt should have assigned a new id, still %q", s.ID)
				}
				return nil
			},
		}},
	})
}

func TestAccAuthorizedKey(t *testing.T) {
	m := newMockUAPI()
	defer m.Close()
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{{
			Config: providerHCL(m.URL) + `
resource "uapi_authorized_key" "k" {
  key = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAImock me@host"
}`,
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr("uapi_authorized_key.k", "type", "ssh-ed25519"),
				resource.TestCheckResourceAttr("uapi_authorized_key.k", "comment", "me@host"),
				resource.TestCheckResourceAttrSet("uapi_authorized_key.k", "id"),
			),
		}},
	})
}

// A cron job has no update: the id is a hash of the line, so a change to either
// field is a new job. Import recovers both fields, unlike an authorized key.
func TestAccCronJob(t *testing.T) {
	providerCfg, closer := accTarget(t)
	defer closer()
	cfg := func(command string) string {
		return providerCfg + fmt.Sprintf(`
resource "uapi_cron_job" "j" {
  schedule = "0 4 1 jan *"
  command  = %q
}

data "uapi_cron_job" "j" {
  id = uapi_cron_job.j.id
}`, command)
	}
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{
			{
				Config: cfg("true uapiacc-one"),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestMatchResourceAttr("uapi_cron_job.j", "id", regexp.MustCompile(`^[a-f0-9]{12}$`)),
					resource.TestCheckResourceAttr("uapi_cron_job.j", "schedule", "0 4 1 jan *"),
					resource.TestCheckResourceAttr("uapi_cron_job.j", "command", "true uapiacc-one"),
					resource.TestCheckResourceAttr("data.uapi_cron_job.j", "command", "true uapiacc-one"),
					resource.TestCheckResourceAttr("data.uapi_cron_job.j", "runtime.crond_running", "true"),
					resource.TestCheckResourceAttr("data.uapi_cron_job.j", "runtime.runs_as_written", "true"),
				),
			},
			{
				ResourceName:      "uapi_cron_job.j",
				ImportState:       true,
				ImportStateVerify: true,
			},
			{
				Config: cfg("true uapiacc-two"),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("uapi_cron_job.j", plancheck.ResourceActionDestroyBeforeCreate),
					},
				},
				Check: resource.TestCheckResourceAttr("uapi_cron_job.j", "command", "true uapiacc-two"),
			},
		},
	})
}

// uapi answers 409 for a line the crontab already holds, which a second resource
// with the same schedule and command hits.
func TestAccCronJob_duplicate(t *testing.T) {
	providerCfg, closer := accTarget(t)
	defer closer()
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{{
			Config: providerCfg + `
resource "uapi_cron_job" "a" {
  schedule = "0 4 1 jan *"
  command  = "true uapiacc-dup"
}

resource "uapi_cron_job" "b" {
  schedule = "0 4 1 jan *"
  command  = "true uapiacc-dup"
}`,
			ExpectError: regexp.MustCompile(`already holds this schedule and command`),
		}},
	})
}

func TestAccSystemPassword_writeOnly(t *testing.T) {
	m := newMockUAPI()
	defer m.Close()
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{{
			Config: providerHCL(m.URL) + `
resource "uapi_system_password" "root" {
  user                = "root"
  password_wo         = "hunter2hunter2"
  password_wo_version = "1"
}`,
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr("uapi_system_password.root", "user", "root"),
				resource.TestCheckResourceAttr("uapi_system_password.root", "id", "root"),
				resource.TestCheckNoResourceAttr("uapi_system_password.root", "password_wo"), // write-only: never in state
			),
		}},
	})
}

func TestAccPackagePreExisted(t *testing.T) {
	m := newMockUAPI()
	defer m.Close()
	// Seed the package as already installed; managing it must record pre_existed=true
	// so destroy will skip the uninstall.
	m.seedUnmanaged("/packages/installed", "curl", map[string]any{"name": "curl", "installed": true})
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{{
			Config: providerHCL(m.URL) + `
resource "uapi_package" "c" {
  name = "curl"
}`,
			Check: resource.TestCheckResourceAttr("uapi_package.c", "pre_existed", "true"),
		}},
	})
}

func TestAccDataSources(t *testing.T) {
	m := newMockUAPI()
	defer m.Close()
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{{
			Config: providerHCL(m.URL) + `
resource "uapi_network_interface" "lan" {
  proto  = "static"
  ipaddrs = ["192.168.1.1"]
}

data "uapi_network_interface" "lan" {
  id = uapi_network_interface.lan.id
}

data "uapi_dhcp_leases" "all" {}

data "uapi_dhcp_leases6" "all" {}
`,
			Check: resource.ComposeAggregateTestCheckFunc(
				// a lease and an address that a host registered (RFC 9686)
				resource.TestCheckResourceAttr("data.uapi_dhcp_leases6.all", "leases.#", "2"),
				resource.TestCheckResourceAttr("data.uapi_dhcp_leases6.all", "leases.0.self_generated", "false"),
				resource.TestCheckResourceAttr("data.uapi_dhcp_leases6.all", "leases.1.self_generated", "true"),
				resource.TestCheckResourceAttr("data.uapi_dhcp_leases6.all", "leases.1.iaid", "0"),
				resource.TestCheckNoResourceAttr("data.uapi_dhcp_leases6.all", "leases.1.prefix_length"),
				// runtime block surfaced on the data source
				resource.TestCheckResourceAttr("data.uapi_network_interface.lan", "runtime.up", "true"),
				resource.TestCheckResourceAttr("data.uapi_network_interface.lan", "runtime.l3_device", "br-lan"),
				resource.TestCheckResourceAttr("data.uapi_network_interface.lan", "runtime.ipv4_address.0.address", "192.168.1.1"),
				// list data source
				resource.TestCheckResourceAttr("data.uapi_dhcp_leases.all", "leases.0.ip", "192.168.1.50"),
			),
		}},
	})
}

func TestAccOpsDataSources(t *testing.T) {
	m := newMockUAPI()
	defer m.Close()
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{{
			Config: providerHCL(m.URL) + `
data "uapi_whoami" "me" {}
data "uapi_healthz" "h" {}
data "uapi_diagnostics" "d" {}
`,
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr("data.uapi_whoami.me", "token_id", "acc"),
				resource.TestCheckResourceAttr("data.uapi_whoami.me", "scopes.0", "network:write"),
				resource.TestCheckResourceAttr("data.uapi_healthz.h", "status", "ok"),
				resource.TestCheckResourceAttr("data.uapi_healthz.h", "checks.ubus", "ok"),
				resource.TestCheckResourceAttr("data.uapi_diagnostics.d", "uptime_seconds", "12345"),
				resource.TestCheckResourceAttr("data.uapi_diagnostics.d", "lock_state.global_held", "false"),
				resource.TestCheckResourceAttr("data.uapi_diagnostics.d", "recent_errors.0.code", "validation_failed"),
				resource.TestCheckResourceAttr("data.uapi_diagnostics.d", "recent_errors.0.status", "422"),
				resource.TestCheckNoResourceAttr("data.uapi_diagnostics.d", "recent_errors.0.reload_error"),
				resource.TestCheckResourceAttr("data.uapi_diagnostics.d", "recent_errors.1.reload_error", "dnsmasq exited with code 1"),
				resource.TestCheckNoResourceAttr("data.uapi_diagnostics.d", "recent_errors.1.restore_error"),
				resource.TestCheckResourceAttr("data.uapi_diagnostics.d", "recent_errors.2.reload_error", "dnsmasq exited with code 1"),
				resource.TestCheckResourceAttr("data.uapi_diagnostics.d", "recent_errors.2.restore_error", "uci commit dhcp failed"),
				resource.TestCheckResourceAttr("data.uapi_diagnostics.d", "management_path.device", "br-lan"),
				// the sweep is opt-in, so it stays empty here
				resource.TestCheckResourceAttr("data.uapi_diagnostics.d", "invalid_sections.#", "0"),
			),
		}},
	})
}

func TestAccTokenEphemeral(t *testing.T) {
	m := newMockUAPI()
	defer m.Close()
	resource.Test(t, resource.TestCase{
		TerraformVersionChecks:   []tfversion.TerraformVersionCheck{tfversion.SkipBelow(tfversion.Version1_10_0)},
		ProtoV6ProviderFactories: accProvidersWithEcho(),
		Steps: []resource.TestStep{{
			// A taken name must fail with the token named, not the bare
			// server message: the operator has to know what to revoke. Runs
			// first so lastTokenCreate below still reflects the minting step.
			Config: providerHCL(m.URL) + `
ephemeral "uapi_token" "t" {
  name   = "dup"
  scopes = ["network:write"]
}

provider "echo" {
  data = ephemeral.uapi_token.t.token
}

resource "echo" "minted" {}
`,
			ExpectError: regexp.MustCompile(`A token named "dup" already exists`),
		}, {
			Config: providerHCL(m.URL) + `
ephemeral "uapi_token" "t" {
  name   = "ci"
  scopes = ["network:write"]
  rate   = 50
  burst  = 100
}

provider "echo" {
  data = ephemeral.uapi_token.t.token
}

resource "echo" "minted" {}
`,
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr("echo.minted", "data", "deadbeefdeadbeefdeadbeefdeadbeef"),
			),
		}},
	})
	// rate/burst are write-only inputs the API never returns, so assert they
	// reached the wire via the captured create body rather than via state.
	if got := m.lastTokenCreate["rate"]; got != float64(50) {
		t.Errorf("rate not sent on mint: got %v, want 50", got)
	}
	if got := m.lastTokenCreate["burst"]; got != float64(100) {
		t.Errorf("burst not sent on mint: got %v, want 100", got)
	}
}
