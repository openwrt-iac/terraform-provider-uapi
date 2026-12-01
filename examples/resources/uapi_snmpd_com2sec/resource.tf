resource "uapi_snmpd_com2sec" "example" {
  secname   = "ro"
  source    = "default"
  community = "public"
}
