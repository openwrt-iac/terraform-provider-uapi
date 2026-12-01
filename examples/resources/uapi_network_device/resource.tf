resource "uapi_network_device" "example" {
  name  = "br-guest"
  type  = "bridge"
  ports = ["lan3"]
}
