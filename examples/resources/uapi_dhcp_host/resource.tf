resource "uapi_dhcp_host" "example" {
  name = "nas"
  ip   = "192.168.1.10"
  macs = ["02:00:00:00:00:10"]
}
