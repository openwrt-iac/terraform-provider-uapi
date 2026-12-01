resource "uapi_wireless_interface" "example" {
  device     = ["radio0"]
  mode       = "ap"
  ssid       = "home"
  encryption = "psk2"
  key        = var.wifi_key
  network    = ["lan"]
}
