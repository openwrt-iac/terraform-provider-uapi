resource "uapi_dhcp_cname" "example" {
  cname  = "files.lan"
  target = "nas.lan"
}
