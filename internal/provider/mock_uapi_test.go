package provider

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// mockUAPI is an in-process fake of the uapi curated API, good enough to drive
// the provider end to end (CRUD, adopt, ETag/If-Match, singletons, a couple of
// non-uci specials) without a real router. It is JSON-native, mirroring what
// uapi's fromUci emits (real booleans, arrays), not uci's "1"/"0" strings.
type mockUAPI struct {
	*httptest.Server
	mu sync.Mutex
	// store[collection][id] = object
	store   map[string]map[string]map[string]any
	counter int
	// runtime injected on GET for these collections
	runtime map[string]map[string]any
	// lastTokenCreate is the decoded body of the most recent POST /tokens.
	lastTokenCreate map[string]any
	// wgPeerRuntime is the runtime block answered on a GET of a wireguard peer:
	// nil mirrors "uapi did not read the kernel", which reads as all null. A write
	// answers no runtime key, as uapi answers {}.
	wgPeerRuntime map[string]any
	// kernelUnread is the X-Kernel-Unread header of the kernelPeers answer:
	// the up interfaces whose kernel uapi could not read. Empty sends no header.
	kernelUnread string
	// kernelPeers answers GET /network/wireguard_kernel_peers.
	kernelPeers []map[string]any
	// interruptedWrites answers the interrupted_writes of GET /diagnostics. uapi
	// 3.5.0 always sends the key, so nil answers an empty list.
	interruptedWrites []any
	// emptySweep answers a ?validate=1 with an empty invalid_sections, which is what
	// a router with nothing wrong sends: the key is present and empty, verified
	// against a real 2.5.0 build.
	emptySweep bool
	// crondStopped makes cron job responses report runtime.crond_running false,
	// which is what uapi sends when the cron init script exited 0 but procd has
	// no running crond.
	crondStopped bool
}

func newMockUAPI() *mockUAPI {
	m := &mockUAPI{
		store:   map[string]map[string]map[string]any{},
		runtime: map[string]map[string]any{},
	}
	m.Server = httptest.NewServer(http.HandlerFunc(m.handle))
	return m
}

func etagOf(obj map[string]any) string {
	cp := map[string]any{}
	for k, v := range obj {
		if k == "runtime" {
			continue
		}
		cp[k] = v
	}
	b, _ := json.Marshal(cp) // Go sorts map keys: deterministic
	sum := sha256.Sum256(b)
	return `"` + hex.EncodeToString(sum[:])[:12] + `"`
}

// mirrorIpaddr reproduces how uapi stores a network interface's address: `ipaddr`
// and `ipaddrs` are one uci option, toUci prefers the list whenever it is
// non-empty, and fromUci then fills both names from that single key. Faithful
// enough to catch a client that sends back a stale pinned mirror, which the list
// preference would silently apply over the value the caller actually set.
func mirrorIpaddr(obj map[string]any) {
	if list, _ := obj["ipaddrs"].([]any); len(list) > 0 {
		obj["ipaddr"] = list[0]
		return
	}
	if s, ok := obj["ipaddr"].(string); ok && s != "" {
		obj["ipaddrs"] = []any{s}
		return
	}
	delete(obj, "ipaddr")
	delete(obj, "ipaddrs")
}

// ovpnFields are the fields of proto openvpn (uapi 4.0), the write-only ones and
// their has_* flags included.
var ovpnFields = []string{"auth", "ca", "cert", "cert_password", "cipher", "client", "client_to_client",
	"config", "crl_verify", "data_ciphers", "dev", "dev_type", "dh", "duplicate_cn", "float", "group",
	"ifconfig", "ifconfig_pool", "keepalive", "key", "local", "log", "log_append", "lport", "mute", "nobind",
	"ovpnproto", "persist_key", "persist_tun", "ping", "ping_restart", "pkcs12", "port", "push", "remote",
	"remote_cert_tls", "route", "route_gateway", "rport", "server", "server_bridge", "tls_auth", "tls_client",
	"tls_crypt", "tls_server", "topology", "user", "verb", "verify_x509_name",
	"has_key", "has_tls_auth", "has_pkcs12", "has_cert_password"}

// loginProtos take username and password (uapi 4.0).
var loginProtos = []string{"pppoe", "ppp", "wwan", "openvpn"}

// ifaceWriteOnly are the write-only secrets of network/interfaces besides
// private_key, which the older cases cover on their own terms.
var ifaceWriteOnly = []string{"key", "tls_auth", "pkcs12", "cert_password", "password"}

func init() {
	for _, f := range ovpnFields {
		ifaceFieldProtos[f] = []string{"openvpn"}
	}
	for _, f := range []string{"username", "password", "has_password"} {
		ifaceFieldProtos[f] = loginProtos
	}
}

// ifaceFieldProtos copies uapi's FIELD_PROTOS (src/resources/network.interfaces.uc
// as of 4.0.0): the protos that take each field, every other field applying to
// every proto. It is written out here rather than taken from the generated table,
// so that a misread of the spec's allOf entries fails the suite.
var ifaceFieldProtos = map[string][]string{
	"ipaddr": {"static"}, "ipaddrs": {"static"}, "ip6addrs": {"static"},
	"netmask": {"static"}, "broadcast": {"static"}, "gateway": {"static"}, "ip6gw": {"static"},
	"ip6prefix":      {"static", "dhcpv6", "wireguard"},
	"broadcast_flag": {"dhcp"}, "hostname": {"dhcp"},
	"clientid":     {"dhcp", "dhcpv6"},
	"reqaddress":   {"dhcpv6"},
	"reqprefix":    {"dhcpv6", "pppoe", "ppp"},
	"sourcefilter": {"dhcpv6", "pppoe", "ppp"},
	"peerdns":      {"dhcp", "dhcpv6", "pppoe", "ppp", "wwan", "openvpn"},
	"private_key":  {"wireguard"}, "has_private_key": {"wireguard"}, "listen_port": {"wireguard"},
	"addresses": {"wireguard"}, "nohostroute": {"wireguard", "openvpn"},
}

var ifaceProtos = []string{"static", "dhcp", "dhcpv6", "pppoe", "none", "ppp", "wwan", "wireguard", "openvpn"}

// ifaceApplies is uapi's applies(). On a proto that uapi does not model, every
// field applies except `broadcast_flag` and `has_private_key`, which are the
// dhcp and wireguard readings of their uci options.
func ifaceApplies(field, proto string) bool {
	protos, ok := ifaceFieldProtos[field]
	if !ok || slices.Contains(protos, proto) {
		return true
	}
	return !slices.Contains(ifaceProtos, proto) && field != "broadcast_flag" && field != "has_private_key"
}

// ifaceScopeErrors is uapi's 422 for a field that the request names with a value
// and that the proto does not take. null, "" and [] ask for nothing and pass.
func ifaceScopeErrors(named map[string]any, proto string) []any {
	var errs []any
	for k, v := range named {
		if v == nil || v == "" || k == "ipaddr" || strings.HasPrefix(k, "has_") || ifaceApplies(k, proto) {
			continue
		}
		if list, ok := v.([]any); ok && len(list) == 0 {
			continue
		}
		errs = append(errs, map[string]any{"field": k, "code": "conflict",
			"message": "applies only when proto is " + strings.Join(ifaceFieldProtos[k], ", ")})
	}
	return errs
}

// scopeRefused writes uapi's 422 and reports true when the request names a field
// that the interface's proto does not take. The type gate also refuses a named
// proto outside the request enum, so only a PATCH that leaves `proto` out
// reaches an interface on a proto that uapi does not model.
func scopeRefused(w http.ResponseWriter, coll string, named map[string]any, proto any) bool {
	if coll != "/network/interfaces" {
		return false
	}
	if p, ok := named["proto"].(string); ok && !slices.Contains(ifaceProtos, p) {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
			"code": "validation_failed", "message": "Request body failed validation",
			"errors": []any{map[string]any{"field": "proto", "code": "not_in_enum", "message": "must be one of the modelled protos"}},
		}, "")
		return true
	}
	p, _ := proto.(string)
	errs := ifaceScopeErrors(named, p)
	if len(errs) == 0 {
		return false
	}
	writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
		"code": "validation_failed", "message": "Request body failed validation", "errors": errs,
	}, "")
	return true
}

var wirelessWriteOnly = []string{"key", "r0kh", "r1kh"}

// keepWriteOnly mirrors uapi keeping a stored secret that a PUT leaves out, since
// a read never returns it. On network/interfaces, a write that changes proto
// removes the secrets and username that it does not send (uapi 4.0).
func keepWriteOnly(coll string, stored, body map[string]any) {
	switch coll {
	case "/wireless/interfaces":
		for _, k := range wirelessWriteOnly {
			if _, sent := body[k]; !sent && stored[k] != nil {
				body[k] = stored[k]
			}
		}
	case "/network/interfaces":
		if p, ok := body["proto"]; ok && p != stored["proto"] {
			return
		}
		for _, k := range ifaceWriteOnly {
			if v, sent := body[k]; (!sent || v == nil) && stored[k] != nil {
				body[k] = stored[k]
			}
		}
	}
}

// dropOnProtoSwitch is the PATCH form of the proto-switch rule of uapi 4.0: the
// login and the secrets go unless the request sends them.
func dropOnProtoSwitch(coll string, stored, body map[string]any) {
	if coll != "/network/interfaces" {
		return
	}
	if p, ok := body["proto"]; !ok || p == stored["proto"] {
		return
	}
	for _, k := range append([]string{"username"}, ifaceWriteOnly...) {
		if _, sent := body[k]; !sent {
			delete(stored, k)
		}
	}
}

// normalizeStored applies the per-collection server-side shaping the provider has
// to round-trip against.
func normalizeStored(coll string, obj map[string]any) {
	if coll == "/wireless/interfaces" {
		// uci cannot store an empty list, so uapi drops a `[]` on write and the
		// read answers null: has_r0kh and friends must answer false for it.
		for _, k := range wirelessWriteOnly {
			if arr, ok := obj[k].([]any); ok && len(arr) == 0 {
				delete(obj, k)
			}
		}
	}
	if coll == "/network/interfaces" {
		// An empty string removes a write-only secret.
		for _, k := range ifaceWriteOnly {
			if obj[k] == "" {
				delete(obj, k)
			}
		}
		// toUci drops what the proto does not take, so a read leaves it out.
		proto, _ := obj["proto"].(string)
		for k := range obj {
			if !ifaceApplies(k, proto) {
				delete(obj, k)
			}
		}
		// A write may still send ip6prefix as a space-separated string, and a read
		// is always the list of its words.
		if s, ok := obj["ip6prefix"].(string); ok {
			words := []any{}
			for _, w := range strings.Fields(s) {
				words = append(words, w)
			}
			obj["ip6prefix"] = words
		}
		// fromUci reads an unset nohostroute through strict_bool, so it is false on
		// wireguard, where the other protos leave it out.
		if _, ok := obj["nohostroute"]; !ok && proto == "wireguard" {
			obj["nohostroute"] = false
		}
		mirrorIpaddr(obj)
	}
	dropEmptyLists(obj)
	if match, ok := obj["match"].(map[string]any); ok {
		dropEmptyLists(match)
	}
}

// dropEmptyLists reproduces uci, which cannot store an empty list: uapi drops a
// `[]` on write and reads the absent option back as null.
func dropEmptyLists(obj map[string]any) {
	for k, v := range obj {
		if list, ok := v.([]any); ok && len(list) == 0 {
			delete(obj, k)
		}
	}
}

func (m *mockUAPI) ifMatch(r *http.Request) string {
	if v := r.Header.Get("If-Match"); v != "" {
		return v
	}
	return r.URL.Query().Get("if_match")
}

func writeJSON(w http.ResponseWriter, status int, body map[string]any, etag string) {
	if etag != "" {
		w.Header().Set("ETag", etag)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func apiErr(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]any{"code": code, "message": code}, "")
}

// seedUnmanaged inserts a pre-existing anonymous section (managed=false) for adopt tests.
// The section is round-tripped through JSON so the store holds wire-shaped values
// (numbers as float64, like a decode), which a merge PATCH then leaves untouched
// in the same shape a real read answers.
func (m *mockUAPI) seedUnmanaged(coll, id string, obj map[string]any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.store[coll] == nil {
		m.store[coll] = map[string]map[string]any{}
	}
	obj["id"] = id
	obj["managed"] = false
	if raw, err := json.Marshal(obj); err == nil {
		stored := map[string]any{}
		if err := json.Unmarshal(raw, &stored); err == nil {
			m.store[coll][id] = stored
			return
		}
	}
	m.store[coll][id] = obj
}

func (m *mockUAPI) handle(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	path := r.URL.Path

	// Specials.
	switch {
	case path == "/system/password" && r.Method == http.MethodPost:
		w.WriteHeader(http.StatusNoContent)
		return
	case path == "/network/wireguard_kernel_peers" && r.Method == http.MethodGet:
		w.Header().Set("Content-Type", "application/json")
		if m.kernelUnread != "" {
			w.Header().Set("X-Kernel-Unread", m.kernelUnread)
		}
		_ = json.NewEncoder(w).Encode(m.kernelPeers)
		return
	case path == "/dhcp/leases" && r.Method == http.MethodGet && r.URL.Query().Get("family") == "v6":
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"duid": "00010203", "iaid": "abcd", "interface": "br-lan", "ia_type": "IA_PD", "ip": "2001:db8::", "prefix_length": 60, "expires_at": 1893456000, "hostname": nil, "self_generated": false, "runtime": map[string]any{}},
			{"duid": "00010204", "iaid": "0", "interface": "br-lan", "ia_type": "IA_NA", "ip": "2001:db8:0:1::42", "prefix_length": nil, "expires_at": 1893457000, "hostname": "dyn-00010204", "self_generated": true, "runtime": map[string]any{}},
		})
		return
	case path == "/dhcp/leases" && r.Method == http.MethodGet:
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"mac": "aa:bb:cc:dd:ee:ff", "ip": "192.168.1.50", "hostname": "nuc", "expires_at": 1893456000, "duid": nil, "runtime": map[string]any{}},
		})
		return
	case path == "/system/authorized_keys":
		m.handleAuthKeys(w, r, "")
		return
	case strings.HasPrefix(path, "/system/authorized_keys/"):
		m.handleAuthKeys(w, r, strings.TrimPrefix(path, "/system/authorized_keys/"))
		return
	case path == "/system/cron_jobs":
		m.handleCronJobs(w, r, "")
		return
	case strings.HasPrefix(path, "/system/cron_jobs/"):
		m.handleCronJobs(w, r, strings.TrimPrefix(path, "/system/cron_jobs/"))
		return
	case path == "/uapi/tokens" && r.Method == http.MethodPost:
		body := m.decode(r)
		m.lastTokenCreate = body
		name, _ := body["name"].(string)
		// "dup" stands for a name that is already taken, so a test can check
		// the 409 diagnostic.
		if name == "dup" {
			writeJSON(w, http.StatusConflict, map[string]any{"code": "conflict", "message": "a token with this name already exists"}, "")
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"name": name, "bearer": "deadbeefdeadbeefdeadbeefdeadbeef"}, "")
		return
	case strings.HasPrefix(path, "/uapi/tokens/") && r.Method == http.MethodDelete:
		w.WriteHeader(http.StatusNoContent)
		return
	case path == "/uapi/whoami" && r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{
			"token_id":      "acc",
			"scopes":        []any{"network:write", "firewall:write"},
			"source_ip":     "10.0.0.2",
			"expires_at":    1893456000,
			"allowed_cidrs": []any{},
			"last_used_at":  nil,
			"last_used_ip":  nil,
		}, "")
		return
	case path == "/healthz" && r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "ok",
			"version": "2.0.0",
			"checks":  map[string]any{"ubus": "ok", "uci": "ok", "lock_dir": "ok", "time_sync": "ok"},
		}, "")
		return
	case path == "/uapi/diagnostics" && r.Method == http.MethodGet:
		body := map[string]any{
			"version":          "2.0.0",
			"uptime_seconds":   12345,
			"resources_loaded": []any{"network:interface", "firewall:rule"},
			"lock_state":       map[string]any{"global_held": false, "per_package": map[string]any{}},
			// The three value shapes uapi reports: used, present but unusable,
			// and not created yet. Keys without dots, so the acc test can
			// address them through the attribute path.
			"state_dirs": map[string]any{
				"/var/run/uapi": true, "/var/run/uapi/locks": false, "/var/run/uapi/queue": nil,
			},
			"recent_errors": []any{map[string]any{
				"ts": 1893456000, "request_id": "req-err-1", "code": "validation_failed",
				"status": 422, "method": "POST", "path": "/api/v4/firewall/rules", "message": "bad",
				"reload_error": nil, "restore_error": nil,
			}, map[string]any{
				"ts": 1893456060, "request_id": "req-err-2", "code": "reload_failed_restored",
				"status": 500, "method": "PUT", "path": "/api/v4/dhcp/hosts/h1", "message": "reload failed, restored",
				"reload_error": "dnsmasq exited with code 1", "restore_error": nil,
			}, map[string]any{
				"ts": 1893456120, "request_id": "req-err-3", "code": "reload_failed_unrecovered",
				"status": 500, "method": "PUT", "path": "/api/v4/dhcp/hosts/h1", "message": "reload failed, restore failed",
				"reload_error": "dnsmasq exited with code 1", "restore_error": "uci commit dhcp failed",
			}},
			// Always present, unlike the sweep below.
			"management_path": map[string]any{
				"address": "192.168.1.10", "device": "br-lan", "interface": "lan",
			},
			"request_id": "req-acc-1",
			"limits": map[string]any{
				"max_body_bytes": 262144, "max_body_containers": 2000, "body_read_s": 10, "reload_budget_s": 20,
			},
			"interrupted_writes": []any{},
			"stopped_instances":  []any{map[string]any{"service": "dnsmasq", "instance": "cfg01411c"}},
		}
		if m.interruptedWrites != nil {
			body["interrupted_writes"] = m.interruptedWrites
		}
		// The sweep is opt-in, so the three keys it fills are absent without it.
		if r.URL.Query().Get("validate") == "1" {
			body["swept_resources"] = []any{"firewall:rules", "network:interfaces"}
			body["skipped_for_scope"] = []any{"dhcp:hosts"}
			body["invalid_sections"] = []any{}
			if !m.emptySweep {
				body["invalid_sections"] = []any{map[string]any{
					"resource": "firewall/rules", "id": "cfg0a1b2c", "managed": false,
					"errors": []any{map[string]any{
						"field": "match.dest_port", "code": "port_requires_tcp_udp",
						"message": "a port match needs every proto to be tcp or udp",
					}},
				}}
			}
		}
		writeJSON(w, http.StatusOK, body, "")
		return
	}

	// Generic routing by path shape + method. The provider's access patterns are
	// disjoint: it only GET/PATCHes a 2-segment path for singletons, only POSTs a
	// 2-segment path to create in a collection, and uses 3 segments for items.
	segs := strings.Split(strings.Trim(path, "/"), "/")
	switch len(segs) {
	case 1: // /system
		m.handleSingleton(w, r, path)
	case 2: // /a/b
		if r.Method == http.MethodPost {
			m.handleCollectionCreate(w, r, path)
		} else {
			m.handleSingleton(w, r, path)
		}
	case 3: // /a/b/c
		m.handleItem(w, r, "/"+segs[0]+"/"+segs[1], segs[2])
	case 4: // /a/b/c/adopt
		if segs[3] == "adopt" && r.Method == http.MethodPost {
			m.handleAdopt(w, r, "/"+segs[0]+"/"+segs[1], segs[2])
		} else {
			apiErr(w, http.StatusNotFound, "not_found")
		}
	default:
		apiErr(w, http.StatusNotFound, "not_found")
	}
}

func (m *mockUAPI) decode(r *http.Request) map[string]any {
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	if body == nil {
		body = map[string]any{}
	}
	return body
}

func (m *mockUAPI) handleCollectionCreate(w http.ResponseWriter, r *http.Request, coll string) {
	body := m.decode(r)
	if scopeRefused(w, coll, body, body["proto"]) {
		return
	}
	// Caller-supplied section name (settable id, uapi >= 2.2.0): use it and 409
	// if it collides; otherwise assign a synthetic id.
	id, _ := body["id"].(string)
	if id == "" && coll == "/network/interfaces" {
		// uapi aliases a network interface's create-only `name` to the section id.
		if n, ok := body["name"].(string); ok && n != "" {
			id = n
		}
	}
	if id != "" {
		if m.store[coll][id] != nil {
			// uapi reports an id/name collision as a 422 validation_failed with a
			// "conflict" field error, not a 409.
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
				"code":    "validation_failed",
				"message": "Request body failed validation",
				"errors":  []any{map[string]any{"field": "id", "code": "conflict", "message": "section already exists"}},
			}, "")
			return
		}
	} else {
		m.counter++
		id = fmt.Sprintf("x_%d", m.counter)
	}
	body["id"] = id
	body["managed"] = true
	normalizeStored(coll, body)
	if m.store[coll] == nil {
		m.store[coll] = map[string]map[string]any{}
	}
	m.store[coll][id] = body
	out := m.withRuntime(coll, body)
	if coll == "/packages/feeds" {
		// uapi returns update_status to the create only, never to a read.
		out["update_status"] = "ok"
	}
	writeJSON(w, http.StatusOK, out, etagOf(body))
}

func (m *mockUAPI) handleItem(w http.ResponseWriter, r *http.Request, coll, id string) {
	obj := m.store[coll][id]
	switch r.Method {
	case http.MethodGet:
		if obj == nil {
			apiErr(w, http.StatusNotFound, "not_found")
			return
		}
		out := m.withRuntime(coll, obj)
		if coll == "/network/wireguard_peers" {
			// Only a GET reads the kernel; a write answers {}, which the parse of a
			// missing runtime key gives as all null. A nil block is "not read",
			// which must never read as in_kernel false.
			if m.wgPeerRuntime != nil {
				out["runtime"] = m.wgPeerRuntime
			}
		}
		writeJSON(w, http.StatusOK, out, etagOf(obj))
	case http.MethodPut, http.MethodPatch:
		if obj == nil {
			apiErr(w, http.StatusNotFound, "not_found")
			return
		}
		if im := m.ifMatch(r); im != "" && im != etagOf(obj) {
			apiErr(w, http.StatusPreconditionFailed, "precondition_failed")
			return
		}
		body := m.decode(r)
		proto := body["proto"]
		if r.Method == http.MethodPatch && proto == nil {
			proto = obj["proto"]
		}
		if scopeRefused(w, coll, body, proto) {
			return
		}
		if r.Method == http.MethodPut {
			body["id"] = id
			body["managed"] = obj["managed"]
			keepWriteOnly(coll, obj, body)
			normalizeStored(coll, body)
			m.store[coll][id] = body
		} else {
			// RFC 7396: null removes the key. A write-only secret is the one
			// exception: uapi keeps the stored secret for an absent key and
			// for null, with both methods.
			dropOnProtoSwitch(coll, obj, body)
			for k, v := range body {
				if v == nil {
					if coll == "/wireless/interfaces" && slices.Contains(wirelessWriteOnly, k) ||
						coll == "/network/interfaces" && slices.Contains(ifaceWriteOnly, k) {
						continue
					}
					delete(obj, k)
					continue
				}
				obj[k] = v
			}
			normalizeStored(coll, obj)
		}
		writeJSON(w, http.StatusOK, m.withRuntime(coll, m.store[coll][id]), etagOf(m.store[coll][id]))
	case http.MethodDelete:
		if obj == nil {
			apiErr(w, http.StatusNotFound, "not_found")
			return
		}
		if im := m.ifMatch(r); im != "" && im != etagOf(obj) {
			apiErr(w, http.StatusPreconditionFailed, "precondition_failed")
			return
		}
		delete(m.store[coll], id)
		w.WriteHeader(http.StatusNoContent)
	default:
		apiErr(w, http.StatusMethodNotAllowed, "method_not_allowed")
	}
}

func (m *mockUAPI) handleAdopt(w http.ResponseWriter, r *http.Request, coll, id string) {
	obj := m.store[coll][id]
	if obj == nil {
		apiErr(w, http.StatusNotFound, "not_found")
		return
	}
	// Named section: adopt keeps the name (uapi >= 2.2.0), an idempotent ack that
	// only flips managed. Only an anonymous cfgXXXX section is renamed to a stable id.
	if !strings.HasPrefix(id, "cfg") {
		obj["managed"] = true
		writeJSON(w, http.StatusOK, obj, etagOf(obj))
		return
	}
	m.counter++
	newID := fmt.Sprintf("x_%d", m.counter)
	delete(m.store[coll], id)
	obj["id"] = newID
	obj["managed"] = true
	m.store[coll][newID] = obj
	writeJSON(w, http.StatusOK, obj, etagOf(obj))
}

func (m *mockUAPI) handleSingleton(w http.ResponseWriter, r *http.Request, path string) {
	if m.store[path] == nil {
		m.store[path] = map[string]map[string]any{"_": {"id": "cfg_sys", "managed": false}}
	}
	obj := m.store[path]["_"]
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, obj, etagOf(obj))
	case http.MethodPatch:
		if im := m.ifMatch(r); im != "" && im != etagOf(obj) {
			apiErr(w, http.StatusPreconditionFailed, "precondition_failed")
			return
		}
		// RFC 7396: null removes the key.
		for k, v := range m.decode(r) {
			if v == nil {
				delete(obj, k)
				continue
			}
			obj[k] = v
		}
		writeJSON(w, http.StatusOK, obj, etagOf(obj))
	default:
		apiErr(w, http.StatusMethodNotAllowed, "method_not_allowed")
	}
}

func (m *mockUAPI) handleAuthKeys(w http.ResponseWriter, r *http.Request, id string) {
	coll := "/system/authorized_keys"
	if m.store[coll] == nil {
		m.store[coll] = map[string]map[string]any{}
	}
	switch {
	case id == "" && r.Method == http.MethodPost:
		body := m.decode(r)
		line, _ := body["key"].(string)
		parts := strings.Fields(line)
		typ, comment := "", ""
		if len(parts) > 0 {
			typ = parts[0]
		}
		if len(parts) > 2 {
			comment = parts[2]
		}
		sum := sha256.Sum256([]byte(line))
		kid := hex.EncodeToString(sum[:])[:12]
		obj := map[string]any{"id": kid, "type": typ, "comment": comment}
		m.store[coll][kid] = obj
		writeJSON(w, http.StatusOK, obj, etagOf(obj))
	case id != "" && r.Method == http.MethodGet:
		obj := m.store[coll][id]
		if obj == nil {
			apiErr(w, http.StatusNotFound, "not_found")
			return
		}
		writeJSON(w, http.StatusOK, obj, etagOf(obj))
	case id != "" && r.Method == http.MethodDelete:
		delete(m.store[coll], id)
		w.WriteHeader(http.StatusNoContent)
	default:
		apiErr(w, http.StatusMethodNotAllowed, "method_not_allowed")
	}
}

// handleCronJobs keeps the uapi wire shape: a content-derived id, 409 on a
// duplicate line, and runtime reporting crond's state on every read and write.
func (m *mockUAPI) handleCronJobs(w http.ResponseWriter, r *http.Request, id string) {
	coll := "/system/cron_jobs"
	if m.store[coll] == nil {
		m.store[coll] = map[string]map[string]any{}
	}
	view := func(obj map[string]any) map[string]any {
		out := map[string]any{"runtime": map[string]any{"crond_running": !m.crondStopped, "runs_as_written": true}}
		for k, v := range obj {
			out[k] = v
		}
		return out
	}
	switch {
	case id == "" && r.Method == http.MethodPost:
		body := m.decode(r)
		schedule, _ := body["schedule"].(string)
		command, _ := body["command"].(string)
		sum := sha256.Sum256([]byte(schedule + " " + command))
		cid := hex.EncodeToString(sum[:])[:12]
		if m.store[coll][cid] != nil {
			writeJSON(w, http.StatusConflict, map[string]any{"code": "conflict", "message": "cron job " + cid + " already present"}, "")
			return
		}
		obj := map[string]any{"id": cid, "schedule": schedule, "command": command}
		m.store[coll][cid] = obj
		writeJSON(w, http.StatusOK, view(obj), "")
	case id != "" && r.Method == http.MethodGet:
		obj := m.store[coll][id]
		if obj == nil {
			apiErr(w, http.StatusNotFound, "not_found")
			return
		}
		writeJSON(w, http.StatusOK, view(obj), "")
	case id != "" && r.Method == http.MethodDelete:
		obj := m.store[coll][id]
		if obj == nil {
			apiErr(w, http.StatusNotFound, "not_found")
			return
		}
		delete(m.store[coll], id)
		writeJSON(w, http.StatusOK, view(obj), "")
	default:
		apiErr(w, http.StatusMethodNotAllowed, "method_not_allowed")
	}
}

// withRuntime injects a canned runtime block so runtime data-source tests have data.
func (m *mockUAPI) withRuntime(coll string, obj map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range obj {
		out[k] = v
	}
	switch coll {
	case "/network/interfaces":
		if _, ok := out["private_key"]; ok {
			out["has_private_key"] = true
			delete(out, "private_key")
		}
		proto, _ := out["proto"].(string)
		for _, k := range ifaceWriteOnly {
			if ifaceApplies(k, proto) {
				_, ok := out[k]
				out["has_"+k] = ok
			}
			delete(out, k)
		}
		out["runtime"] = map[string]any{
			"up": true, "pending": false, "available": true,
			"l3_device": "br-lan", "uptime": 1234,
			"ipv4_address": []any{map[string]any{"address": "192.168.1.1", "mask": 24}},
			"route":        []any{map[string]any{"target": "0.0.0.0", "mask": 0, "nexthop": "192.168.1.254"}},
		}
	case "/wireless/interfaces":
		for _, k := range wirelessWriteOnly {
			_, ok := out[k]
			out["has_"+k] = ok
			delete(out, k)
		}
		out["runtime"] = map[string]any{"ifname": "wlan0", "channel": 36, "signal": -52, "assoclist_count": 3}
	}
	return out
}

// checkStored compares with the stored JSON type, so a number sent as a string fails as uapi
// would refuse it. A nil want checks that the option is gone.
func (m *mockUAPI) checkStored(coll, id, key string, want any) resource.TestCheckFunc {
	return func(*terraform.State) error {
		m.mu.Lock()
		defer m.mu.Unlock()
		got, ok := m.store[coll][id][key]
		if want == nil && ok {
			return fmt.Errorf("stored %s.%s = %v, want it removed", id, key, got)
		}
		if want != nil && !reflect.DeepEqual(got, want) {
			return fmt.Errorf("stored %s.%s = %#v, want %#v", id, key, got, want)
		}
		return nil
	}
}
