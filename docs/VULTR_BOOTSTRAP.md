# Vultr bootstrap asset

The repository keeps the Debian bootstrap as a reviewed Bash template at
`scripts/bootstrap/minecraft-debian.sh.tmpl`. The checked-in asset contains no
deployment IP, Wasabi bucket or prefix, or provider credential. The Go
`gsc-bootstrap` command validates the deployment settings, renders the script
in memory, and creates a new Vultr startup script. It does not update or delete
existing startup scripts and does not create a VM.

The command requires the controller IP (the controller's public IPv4 address,
or a public IPv4 CIDR no broader than `/16`), two distinct valid ports, and a
safe Wasabi bucket or prefix. The rendered firewall allows
Minecraft and voice chat traffic only from the controller IP, and the security
finalizer restricts SSH to it as well. It defaults
to a dry run. A dry run prints the startup-script name,
SHA-256 digest, and rendered size. It does not read the Vultr credential or
call the provider. Review the checked-in template and the deployment settings
before running the explicit upload command:

```text
gsc-bootstrap upload \
  --name gsc-minecraft-debian \
  --controller-ip <controller-public-ipv4-or-cidr> \
  --minecraft-port <port> \
  --voice-chat-port <port> \
  --wasabi-remote-path <bucket-or-bucket-prefix>
```

The script does not depend on the VM's plan, so one upload serves every plan.
The Minecraft start script sizes the Java heap from the VM's memory each time
the server starts. It keeps a quarter of the memory, and at least 768 MiB, for
the system, the JVM's own memory, and the backup and log tools, and starts the
heap at half of that maximum. A VM with less than 1280 MiB of memory is too
small: the server refuses to start and logs the reason. A resized VM gets a
matching heap at its next start.

After review, add `--execute --confirm-upload gsc-minecraft-debian` to create
one new script record. Choose a new name for each approved revision. The exact
name confirmation is required. Supply the
Vultr key through the `systemd-credential://vultr-bootstrap-api-token`
credential reference in `CREDENTIALS_DIRECTORY`; never pass the key as an
argument or environment variable. If the create result is unknown, inspect the
Vultr account for the named script before retrying, because the API create is
not automatically retried.

The upload command prints the provider script ID and SHA-256 digest, but not
the rendered script or Wasabi path. Record those values with the deployment
configuration. `gsc-pilot provision` now requires both values, retrieves the
saved script by exact ID, verifies it is a boot script and its decoded content
matches the digest, then sends the ID as Vultr's `script_id` on VM creation.
The provider API does not pin a content version, so do not change the saved
script between verification and provider processing.

The Wasabi path is a read-only bootstrap seed. The rendered guest script
refuses in-place mirroring. Use [isolated Wasabi backup ingestion and recovery](WASABI_BACKUP_ISOLATION.md) for a supervised backup.

A
successful upload does not prove that a host booted successfully or that the
game, restore, firewall, and backup services work together. Validate the
rendered asset in an isolated disposable environment before using it for a
real deployment.
