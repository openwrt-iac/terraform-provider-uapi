resource "uapi_network_wireguard_peer" "example" {
  interface   = "wg0"
  public_key  = "xTIBA5rboUvnH4htodjb6e697QjLERt1NAB4mZqp8Dg="
  allowed_ips = ["10.9.0.2/32"]
}
