# Import a managed dhcp domain by its stable id.
terraform import uapi_dhcp_domain.example <id>

# Importing an anonymous (unmanaged) section adopts it (renames to a stable id).
terraform import uapi_dhcp_domain.example cfg0a1b2c
