resource "uapi_network_interface" "example" {
  id      = "guest"
  proto   = "static"
  device  = "br-guest"
  ipaddrs = ["192.168.20.1/24"]
}
