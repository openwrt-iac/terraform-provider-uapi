resource "uapi_snmpd_access" "example" {
  group   = "ro_group"
  context = "none"
  version = "any"
  level   = "noauth"
  prefix  = "exact"
  read    = "all"
  write   = "none"
  notify  = "none"
}
