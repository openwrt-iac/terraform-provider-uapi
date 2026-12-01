resource "uapi_firewall_redirect" "example" {
  name = "web-to-nas"
  match = {
    src_zone  = "wan"
    proto     = ["tcp"]
    src_dport = "8080"
    dest_zone = "lan"
    dest_ip   = "192.168.1.10"
    dest_port = "80"
  }
}
