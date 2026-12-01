resource "uapi_firewall_nat" "example" {
  name   = "masquerade-vpn"
  target = "MASQUERADE"
  match = {
    src_zone = "wan"
    src_ip   = "10.9.0.0/24"
  }
}
