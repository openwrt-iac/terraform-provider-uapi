package main

// examples is the body of the generated resource.tf, by resource type. The
// placeholders of exampleValue are values that uapi refuses, such as
// `ip = "example"`, so the generator fails for a resource with a required field
// or a match block and no entry here.
var examples = map[string]string{
	"firewall_zone": `
name          = "guest"
network       = ["guest"]
input         = "REJECT"
output_policy = "ACCEPT"
forward       = "REJECT"
`,
	"firewall_rule": `
name   = "allow-wireguard"
target = "ACCEPT"
match = {
  src_zone  = "wan"
  proto     = ["udp"]
  dest_port = ["51820"]
}
`,
	"firewall_redirect": `
name = "web-to-nas"
match = {
  src_zone  = "wan"
  proto     = ["tcp"]
  src_dport = "8080"
  dest_zone = "lan"
  dest_ip   = "192.168.1.10"
  dest_port = "80"
}
`,
	"firewall_forwarding": `
src  = "lan"
dest = "wan"
`,
	"firewall_nat": `
name   = "masquerade-vpn"
target = "MASQUERADE"
match = {
  src_zone = "wan"
  src_ip   = "10.9.0.0/24"
}
`,
	"network_interface": `
id      = "guest"
proto   = "static"
device  = "br-guest"
ipaddrs = ["192.168.20.1/24"]
`,
	"network_device": `
name  = "br-guest"
type  = "bridge"
ports = ["lan3"]
`,
	"network_route": `
interface = "lan"
target    = "10.9.0.0/24"
gateway   = "192.168.1.2"
`,
	"network_bridge_vlan": `
device = "br-lan"
vlan   = 10
`,
	"network_wireguard_peer": `
interface   = "wg0"
public_key  = "xTIBA5rboUvnH4htodjb6e697QjLERt1NAB4mZqp8Dg="
allowed_ips = ["10.9.0.2/32"]
`,
	"wireless_device": `
type    = "mac80211"
band    = "5g"
channel = "36"
`,
	"wireless_interface": `
device     = ["radio0"]
mode       = "ap"
ssid       = "home"
encryption = "psk2"
key        = var.wifi_key
network    = ["lan"]
`,
	"dhcp_host": `
name = "nas"
ip   = "192.168.1.10"
macs = ["02:00:00:00:00:10"]
`,
	"dhcp_domain": `
name = "nas.lan"
ip   = "192.168.1.10"
`,
	"dhcp_cname": `
cname  = "files.lan"
target = "nas.lan"
`,
	"dhcp_server": `
interface = "guest"
dhcpv4    = "server"
start     = 100
limit     = 150
`,
	"snmpd_access": `
group   = "ro_group"
context = "none"
version = "any"
level   = "noauth"
prefix  = "exact"
read    = "all"
write   = "none"
notify  = "none"
`,
	"snmpd_com2sec": `
secname   = "ro"
source    = "default"
community = "public"
`,
	"snmpd_group": `
group = "ro_group"
`,
	"sqm_queue": `
interface = "wan"
download  = 100000
upload    = 20000
`,
	"uhttpd_cert": `
commonname = "router.lan"
`,
	"mwan3_member": `
interface = "wan"
metric    = 1
weight    = 3
`,
	"mwan3_policy": `
use_members = ["wan_m1_w3"]
`,
	"mwan3_rule": `
use_policy = "wan_only"
`,
}
