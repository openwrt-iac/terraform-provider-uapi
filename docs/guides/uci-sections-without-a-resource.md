---
page_title: "Managing uci sections that no resource covers"
subcategory: "Guides"
description: |-
  How to manage a uci section that no uapi resource covers, with the Mastercard/restapi provider on the /raw passthrough of uapi. An escape hatch outside this provider.
---

# Managing uci sections that no resource covers

This provider manages only the uci sections that a uapi resource covers. It never uses the
`/raw` passthrough of uapi, because the uci payload has no stability promise across OpenWrt
releases. For another section, such as a firewall `ipset`, a network `route6` or a dhcp
`boot` section, you can use a generic REST provider on `/api/v4/raw/<package>`.

This guide uses [Mastercard/restapi](https://registry.terraform.io/providers/Mastercard/restapi)
3.0.0. It was tested with uapi 4.1.1 and Terraform 1.14.

~> **This is an escape hatch.** For these sections, neither this provider nor uapi checks
the values. uapi writes what you send, reloads the daemon of the package, and commits even
when the result breaks the router. A raw write to `uhttpd` that removes the uapi entry
commits, and the next request gets a 404. The payload follows uci, so an OpenWrt release
that renames an option changes it.

## Use a uapi resource when one exists

uapi 4.1 and 4.2 cover these uci section types. Manage them with the uapi resource of the type,
never through `/raw`. Two writers on one section undo each other at each apply.

| Package | Section types |
|---|---|
| `dhcp` | `cname`, `dhcp`, `dnsmasq`, `domain`, `host`, `odhcpd` |
| `dropbear` | `dropbear` |
| `firewall` | `defaults`, `forwarding`, `nat`, `redirect`, `rule`, `zone` |
| `lldpd` | `lldpd` |
| `mwan3` | `globals`, `interface`, `member`, `policy`, `rule` |
| `network` | `bridge-vlan`, `device`, `interface`, `route`, `rule`, `wireguard_<interface>` |
| `prometheus-node-exporter-lua` | `prometheus-node-exporter-lua` |
| `snmpd` | `access`, `agent`, `com2sec`, `group`, `system` |
| `sqm` | `queue` |
| `system` | `system`, `timeserver` |
| `uhttpd` | `cert`, `uhttpd` |
| `unbound` | `unbound` |
| `unbound_ext` | `unbound_ext` |
| `unbound_srv` | `unbound_srv` |
| `usteer` | `usteer` |
| `vnstat` | `vnstat` |
| `wireless` | `wifi-device`, `wifi-iface` |

If you need another type often, ask for a uapi resource in
[the uapi issues](https://github.com/openwrt-iac/uapi/issues).

## The token

A raw request needs two scopes: `raw:<package>:rw`, and the scope of the section type. For a
type that no uapi resource covers, the second scope is the package. For a firewall `ipset`:

```sh
uapi-token create --name terraform-raw --scope 'raw:firewall:rw' --scope 'firewall:rw'
```

With `raw:firewall:rw` alone, uapi answers `403 insufficient_scope`. The `firewall:rw` scope
also permits writes to every firewall resource of uapi.

## The provider block

```terraform
terraform {
  required_providers {
    restapi = {
      source  = "Mastercard/restapi"
      version = "~> 3.0"
    }
  }
}

variable "uapi_token" {
  type      = string
  sensitive = true
}

provider "restapi" {
  uri                   = "https://192.168.1.1/api/v4"
  headers               = { Authorization = "Bearer ${var.uapi_token}" }
  id_attribute          = "id"
  create_returns_object = true
  write_returns_object  = true
  # insecure = true # only for a self-signed certificate
}
```

## A section

```terraform
resource "restapi_object" "blocklist" {
  path              = "/raw/firewall"
  ignore_changes_to = ["managed"]
  data = jsonencode({
    id      = "blocklist"
    ".type" = "ipset"
    name    = "blocklist"
    match   = ["src_ip"]
    entry   = ["192.0.2.1", "192.0.2.2"]
    enabled = "1"
  })
}
```

Follow these rules:

- **Set `id`.** It is the uci section name, and it takes letters, digits and `_`. Without
  it, uapi generates a name.
- **Write each value as uci stores it.** uci stores text, so a read gives `true` back as
  `"1"`, and each plan then shows `"1" -> true`. Write `"1"` or `"0"`, and write a number
  as a string. A list stays a list.
- **Set `ignore_changes_to = ["managed"]`.** A read adds `managed`, and without this setting
  each plan shows its removal. Do not set `ignore_server_additions`: with restapi 3.0.0, it
  stops all drift detection, also for the options that you configure.
- **Terraform owns the whole section.** An update is a `PUT`, which replaces all options of
  the section. An option that you remove from `data` is removed from the router. An option
  that someone adds outside Terraform appears in the next plan, and the apply removes it.
- **Use one object for each section.** Never point two objects, or an object and a uapi
  resource, at the same section.

## Apply with `-parallelism=1`

uapi holds a lock for each package during a write, and answers `423 locked` to a second
write of the same package. restapi does not retry a `423`: its `retries` block covers only
connection errors and 5xx replies other than 501. So a `423` fails the apply. When two objects, or an object and a uapi resource,
write the same package, run:

```sh
terraform apply -parallelism=1
terraform destroy -parallelism=1
```

A write that uapi refuses with `423` changes nothing on the router, so you can run the apply
again.

## Import

The import id is the path of the section:

```sh
terraform import restapi_object.blocklist /raw/firewall/blocklist
```

The first plan after the import shows an update: the import reads `managed` into `data`.
The apply sends the same options, and uapi commits nothing, because a `PUT` skips each
option that uci already holds as sent. After it, the plan is empty.

## Secrets

restapi keeps the full reply in `api_data` and `api_response`. If the section holds a
secret, the state holds it in clear text. Protect the state, or keep such sections out of
Terraform. The uapi resources keep their secrets write-only, so prefer them.

## Known effects

- **A deleted firewall `ipset` stays in nftables until the firewall restarts.** uapi
  reloads the firewall after the delete, and fw4 then removes the rules but keeps the nft
  set. This is how fw4 reloads, so a LuCI "Save & Apply" that deletes an `ipset` has the
  same effect.
- **Each write reloads the daemons of the package,** as a LuCI save does. The write reply
  says which ones in `reload_services`.
