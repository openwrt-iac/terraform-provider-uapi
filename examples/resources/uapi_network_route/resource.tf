resource "uapi_network_route" "example" {
  interface = "lan"
  target    = "10.9.0.0/24"
  gateway   = "192.168.1.2"
}
