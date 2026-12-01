resource "uapi_firewall_zone" "example" {
  name          = "guest"
  network       = ["guest"]
  input         = "REJECT"
  output_policy = "ACCEPT"
  forward       = "REJECT"
}
