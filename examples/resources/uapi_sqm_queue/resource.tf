resource "uapi_sqm_queue" "example" {
  interface = "wan"
  download  = 100000
  upload    = 20000
}
