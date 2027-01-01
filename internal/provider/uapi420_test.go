package provider

import (
	"fmt"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

// The options that uapi 4.2.0 adds to the firewall sections, which update with
// a PUT: an update that changes another field keeps them, and `[]` clears a list.
// Each section matches only TEST-NET-1 addresses, so a live run changes no traffic.
func TestAccFirewall_uapi420Options(t *testing.T) {
	providerCfg, closer := accTarget(t)
	defer closer()
	cfg := func(name, icmpTypes, weekdays, masqSrc string) string {
		return providerCfg + fmt.Sprintf(`
resource "uapi_firewall_zone" "z" {
  name               = "acc420"
  masq               = true
  masq6              = true
  masq_allow_invalid = true
  masq_src           = %[4]s
  masq_dest          = ["!192.0.2.128/25"]
  log                = 1
  log_limit          = "5/second"
}

resource "uapi_firewall_rule" "r" {
  name        = %[1]q
  target      = "DROP"
  limit       = "10/minute"
  limit_burst = 20
  log         = "acc420: "
  log_limit   = "2/second"
  match = {
    src_zone   = "wan"
    src_ip     = ["192.0.2.1"]
    proto      = ["icmp"]
    icmp_type  = %[2]s
    start_date = "2027-01-01"
    stop_date  = "2037-12-31T23:59:59"
    start_time = "22:00"
    stop_time  = "06:00"
    weekdays   = %[3]s
    utc_time   = true
  }
}

resource "uapi_firewall_redirect" "d" {
  target = "DNAT"
  limit  = "5/second"
  log    = "1"
  match = {
    src_zone  = "wan"
    src_ip    = "192.0.2.2"
    src_dport = "65042"
    dest_ip   = "192.0.2.3"
    proto     = ["tcp"]
    weekdays  = ["Sat", "Sun"]
  }
}

resource "uapi_firewall_nat" "n" {
  target      = "MASQUERADE"
  limit       = "100/second"
  limit_burst = 50
  log         = "0"
  match = {
    src_zone   = "wan"
    src_ip     = "192.0.2.4"
    start_time = "08:00:00"
  }
}`, name, icmpTypes, weekdays, masqSrc)
	}
	full := resource.ComposeAggregateTestCheckFunc(
		resource.TestCheckResourceAttr("uapi_firewall_zone.z", "masq6", "true"),
		resource.TestCheckResourceAttr("uapi_firewall_zone.z", "masq_allow_invalid", "true"),
		resource.TestCheckResourceAttr("uapi_firewall_zone.z", "masq_src.0", "192.0.2.0/25"),
		resource.TestCheckResourceAttr("uapi_firewall_zone.z", "masq_dest.0", "!192.0.2.128/25"),
		resource.TestCheckResourceAttr("uapi_firewall_zone.z", "log", "1"),
		resource.TestCheckResourceAttr("uapi_firewall_zone.z", "log_limit", "5/second"),
		resource.TestCheckResourceAttr("uapi_firewall_rule.r", "limit", "10/minute"),
		resource.TestCheckResourceAttr("uapi_firewall_rule.r", "limit_burst", "20"),
		resource.TestCheckResourceAttr("uapi_firewall_rule.r", "log", "acc420: "),
		resource.TestCheckResourceAttr("uapi_firewall_rule.r", "log_limit", "2/second"),
		resource.TestCheckResourceAttr("uapi_firewall_rule.r", "match.icmp_type.#", "2"),
		resource.TestCheckResourceAttr("uapi_firewall_rule.r", "match.icmp_type.1", "130/0"),
		resource.TestCheckResourceAttr("uapi_firewall_rule.r", "match.start_date", "2027-01-01"),
		resource.TestCheckResourceAttr("uapi_firewall_rule.r", "match.stop_date", "2037-12-31T23:59:59"),
		resource.TestCheckResourceAttr("uapi_firewall_rule.r", "match.stop_time", "06:00"),
		resource.TestCheckResourceAttr("uapi_firewall_rule.r", "match.weekdays.#", "2"),
		resource.TestCheckResourceAttr("uapi_firewall_rule.r", "match.utc_time", "true"),
		resource.TestCheckResourceAttr("uapi_firewall_redirect.d", "limit", "5/second"),
		resource.TestCheckResourceAttr("uapi_firewall_redirect.d", "match.weekdays.#", "2"),
		resource.TestCheckResourceAttr("uapi_firewall_nat.n", "limit_burst", "50"),
		resource.TestCheckResourceAttr("uapi_firewall_nat.n", "log", "0"),
		resource.TestCheckResourceAttr("uapi_firewall_nat.n", "match.start_time", "08:00:00"),
	)
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		ErrorCheck:               accErrorCheck(t),
		Steps: []resource.TestStep{
			{
				Config: cfg("acc420", `["echo-request", "130/0"]`, `["Mon", "Fri"]`, `["192.0.2.0/25"]`),
				Check:  full,
			},
			// A PUT of another change sends the new options back, so they stay.
			{
				Config: cfg("acc420-renamed", `["echo-request", "130/0"]`, `["Mon", "Fri"]`, `["192.0.2.0/25"]`),
				Check: resource.ComposeAggregateTestCheckFunc(full,
					resource.TestCheckResourceAttr("uapi_firewall_rule.r", "name", "acc420-renamed"),
				),
			},
			{ResourceName: "uapi_firewall_rule.r", ImportState: true, ImportStateVerify: true},
			{ResourceName: "uapi_firewall_zone.z", ImportState: true, ImportStateVerify: true},
			{
				Config: cfg("acc420-renamed", `[]`, `[]`, `[]`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("uapi_firewall_rule.r", "match.icmp_type.#", "0"),
					resource.TestCheckResourceAttr("uapi_firewall_rule.r", "match.weekdays.#", "0"),
					resource.TestCheckResourceAttr("uapi_firewall_zone.z", "masq_src.#", "0"),
					resource.TestCheckResourceAttr("uapi_firewall_rule.r", "limit", "10/minute"),
				),
			},
		},
	})
}

// The router advertisement and DHCPv6 options that uapi 4.2.0 adds to a dhcp
// section. The section serves an interface that the router does not have, so
// neither odhcpd nor dnsmasq acts on it in a live run.
func TestAccDhcpServer_uapi420Options(t *testing.T) {
	providerCfg, closer := accTarget(t)
	defer closer()
	cfg := func(ntp string) string {
		return providerCfg + fmt.Sprintf(`
resource "uapi_dhcp_server" "s" {
  id                     = "acc420"
  interface              = "acc420"
  ra_preference          = "high"
  ra_lifetime            = 1800
  ra_maxinterval         = 300
  ra_mininterval         = 100
  ra_mtu                 = 1400
  ra_hoplimit            = 64
  ra_reachabletime       = 30000
  ra_retranstime         = 1000
  ra_pref64              = "64:ff9b::/96"
  max_preferred_lifetime = "30m"
  max_valid_lifetime     = "1h"
  dhcpv6_pd              = false
  dhcpv6_pd_min_len      = 60
  dns_service            = false
  ndproxy_routing        = false
  ipv6_only_preferred    = 1800
  ntp                    = %s
  dnr                    = ["100 dns.example.com 2001:db8::53 alpn=dot"]
}`, ntp)
	}
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		ErrorCheck:               accErrorCheck(t),
		Steps: []resource.TestStep{
			{
				Config: cfg(`["2001:db8::123", "192.0.2.123"]`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("uapi_dhcp_server.s", "ra_preference", "high"),
					resource.TestCheckResourceAttr("uapi_dhcp_server.s", "ra_lifetime", "1800"),
					resource.TestCheckResourceAttr("uapi_dhcp_server.s", "ra_pref64", "64:ff9b::/96"),
					resource.TestCheckResourceAttr("uapi_dhcp_server.s", "max_valid_lifetime", "1h"),
					resource.TestCheckResourceAttr("uapi_dhcp_server.s", "dhcpv6_pd", "false"),
					resource.TestCheckResourceAttr("uapi_dhcp_server.s", "ntp.#", "2"),
					resource.TestCheckResourceAttr("uapi_dhcp_server.s", "dnr.0", "100 dns.example.com 2001:db8::53 alpn=dot"),
				),
			},
			{ResourceName: "uapi_dhcp_server.s", ImportState: true, ImportStateVerify: true},
			{
				Config: cfg(`[]`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("uapi_dhcp_server.s", "ntp.#", "0"),
					resource.TestCheckResourceAttr("uapi_dhcp_server.s", "ra_mtu", "1400"),
				),
			},
		},
	})
}

// The 802.11k, v and w options that uapi 4.2.0 adds. The SSID sets no mode, so
// wifi-scripts sets up nothing for it in a live run.
func TestAccWirelessInterface_uapi420Options(t *testing.T) {
	providerCfg, closer := accTarget(t)
	defer closer()
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		ErrorCheck:               accErrorCheck(t),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
resource "uapi_wireless_interface" "w" {
  device                   = ["radio0"]
  ieee80211k               = true
  rrm_beacon_report        = false
  ieee80211w               = 1
  ieee80211w_max_timeout   = 2000
  ieee80211w_retry_timeout = 300
  time_advertisement       = 2
  time_zone                = "CET-1CEST,M3.5.0,M10.5.0/3"
}`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("uapi_wireless_interface.w", "ieee80211k", "true"),
					resource.TestCheckResourceAttr("uapi_wireless_interface.w", "rrm_beacon_report", "false"),
					resource.TestCheckNoResourceAttr("uapi_wireless_interface.w", "rrm_neighbor_report"),
					resource.TestCheckResourceAttr("uapi_wireless_interface.w", "ieee80211w", "1"),
					resource.TestCheckResourceAttr("uapi_wireless_interface.w", "ieee80211w_max_timeout", "2000"),
					resource.TestCheckResourceAttr("uapi_wireless_interface.w", "time_zone", "CET-1CEST,M3.5.0,M10.5.0/3"),
				),
			},
			{ResourceName: "uapi_wireless_interface.w", ImportState: true, ImportStateVerify: true},
		},
	})
}

// dnsmasq and odhcpd are singletons that serve the router itself, so these run
// against the mock only.
func TestAccDhcpSingletons_uapi420Options(t *testing.T) {
	m := newMockUAPI()
	defer m.Close()
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{
			{
				Config: providerHCL(m.URL) + `
resource "uapi_dhcp_dnsmasq" "d" {
  strictorder      = true
  rebind_localhost = true
  min_cache_ttl    = 60
  queryport        = 5353
  interface        = ["lan"]
  rebind_domain    = ["example.lan"]
}

resource "uapi_dhcp_odhcpd" "o" {
  leasedir = "/tmp/odhcpd/leases"
}`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("uapi_dhcp_dnsmasq.d", "strictorder", "true"),
					resource.TestCheckResourceAttr("uapi_dhcp_dnsmasq.d", "min_cache_ttl", "60"),
					resource.TestCheckResourceAttr("uapi_dhcp_dnsmasq.d", "interface.0", "lan"),
					resource.TestCheckResourceAttr("uapi_dhcp_odhcpd.o", "leasedir", "/tmp/odhcpd/leases"),
					m.checkStored("/dhcp/dnsmasq", "_", "queryport", float64(5353)),
					m.checkStored("/dhcp/odhcpd", "_", "leasedir", "/tmp/odhcpd/leases"),
				),
			},
		},
	})
}

// From uapi 4.2.0 the caller-owned scalars carry x-uapi-clear-on-omit: removing
// one from the configuration removes the option. A collection clears it with the
// PUT or the merge PATCH, a singleton with an explicit null.
func TestAccClearOnOmit_uapi420(t *testing.T) {
	providerCfg, closer := accTarget(t)
	defer closer()
	cfg := func(set bool) string {
		rule, server, wifi := "", "", ""
		if set {
			rule = `
  limit       = "10/minute"
  limit_burst = 20
  log         = "1"
  log_limit   = "2/second"`
			server = `
  ra_mtu        = 1400
  ra_preference = "low"`
			wifi = `
  rrm_beacon_report = false
  ieee80211w        = 1
  time_zone         = "UTC0"`
		}
		sched := `{}`
		if set {
			sched = `{ start_time = "22:00", stop_date = "2037-12-31" }`
		}
		return providerCfg + fmt.Sprintf(`
locals {
  sched = %[4]s
}

resource "uapi_firewall_rule" "r" {
  name   = "acc420-clear"
  target = "DROP"%[1]s
  match = merge({
    src_zone = "wan"
    src_ip   = ["192.0.2.5"]
  }, local.sched)
}

resource "uapi_dhcp_server" "s" {
  id        = "acc420c"
  interface = "acc420c"%[2]s
}

resource "uapi_wireless_interface" "w" {
  device = ["radio0"]%[3]s
}`, rule, server, wifi, sched)
	}
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		ErrorCheck:               accErrorCheck(t),
		Steps: []resource.TestStep{
			{
				Config: cfg(true),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("uapi_firewall_rule.r", "limit", "10/minute"),
					resource.TestCheckResourceAttr("uapi_firewall_rule.r", "match.start_time", "22:00"),
					resource.TestCheckResourceAttr("uapi_dhcp_server.s", "ra_mtu", "1400"),
					resource.TestCheckResourceAttr("uapi_wireless_interface.w", "rrm_beacon_report", "false"),
					resource.TestCheckResourceAttr("uapi_wireless_interface.w", "time_zone", "UTC0"),
				),
			},
			{
				Config: cfg(false),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckNoResourceAttr("uapi_firewall_rule.r", "limit"),
					resource.TestCheckNoResourceAttr("uapi_firewall_rule.r", "limit_burst"),
					resource.TestCheckNoResourceAttr("uapi_firewall_rule.r", "log"),
					resource.TestCheckNoResourceAttr("uapi_firewall_rule.r", "log_limit"),
					resource.TestCheckNoResourceAttr("uapi_firewall_rule.r", "match.start_time"),
					resource.TestCheckNoResourceAttr("uapi_firewall_rule.r", "match.stop_date"),
					resource.TestCheckNoResourceAttr("uapi_dhcp_server.s", "ra_mtu"),
					resource.TestCheckNoResourceAttr("uapi_dhcp_server.s", "ra_preference"),
					resource.TestCheckNoResourceAttr("uapi_wireless_interface.w", "rrm_beacon_report"),
					resource.TestCheckNoResourceAttr("uapi_wireless_interface.w", "ieee80211w"),
					resource.TestCheckNoResourceAttr("uapi_wireless_interface.w", "time_zone"),
				),
			},
		},
	})
}

// A singleton writes with a merge PATCH, so the provider sends null for a
// clear-on-omit field that the configuration leaves out.
func TestAccDhcpDnsmasq_clearOnOmit(t *testing.T) {
	m := newMockUAPI()
	defer m.Close()
	// The router holds a value that the configuration does not set: the first
	// apply removes it, or its read would differ from the planned null.
	m.store["/dhcp/dnsmasq"] = map[string]map[string]any{"_": {"id": "cfg01", "managed": false, "ednspacket_max": float64(1232)}}
	cfg := func(extra string) string {
		return providerHCL(m.URL) + `
resource "uapi_dhcp_dnsmasq" "d" {
  strictorder = true` + extra + `
}`
	}
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{
			{
				Config: cfg("\n  queryport     = 5353\n  min_cache_ttl = 60"),
				Check: resource.ComposeAggregateTestCheckFunc(
					m.checkStored("/dhcp/dnsmasq", "_", "ednspacket_max", nil),
					m.checkStored("/dhcp/dnsmasq", "_", "queryport", float64(5353)),
					resource.TestCheckResourceAttr("uapi_dhcp_dnsmasq.d", "min_cache_ttl", "60"),
				),
			},
			{
				Config: cfg(""),
				Check: resource.ComposeAggregateTestCheckFunc(
					m.checkStored("/dhcp/dnsmasq", "_", "queryport", nil),
					m.checkStored("/dhcp/dnsmasq", "_", "min_cache_ttl", nil),
					resource.TestCheckNoResourceAttr("uapi_dhcp_dnsmasq.d", "queryport"),
					resource.TestCheckResourceAttr("uapi_dhcp_dnsmasq.d", "strictorder", "true"),
				),
			},
		},
	})
}
