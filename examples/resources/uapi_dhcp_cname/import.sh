# Import a managed dhcp cname by its stable id.
terraform import uapi_dhcp_cname.example <id>

# Importing an anonymous (unmanaged) section adopts it (renames to a stable id).
terraform import uapi_dhcp_cname.example cfg0a1b2c
