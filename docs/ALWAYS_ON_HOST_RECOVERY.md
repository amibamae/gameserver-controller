# Rebuild an always-on GSC host

Use this optional Ansible example to install an always-on Debian host or rebuild
one after VM failure. Create the replacement VM yourself and target it with a
one-host inventory. No Ansible daemon or new GSC dependency is required.

Ansible installs the host services. GSC owns the game-server lifecycle, including
creating disposable Vultr backends or starting assigned Proxmox guests, restoring
worlds and reconciling uncertain provider operations. Keep the always-on host out
of GSC's disposable inventory. Never use this playbook for game-VM teardown or
for a routine upgrade. GSC self-updates during an operator-defined maintenance
window are future work, separate from both this rebuild and Paper/plugin updates.

## Prepare

- Build and verify matching Linux `controller` and `controller-setup` binaries
  from a reviewed source revision. On the replacement, stage them and a reviewed
  controller YAML in root-only `/root/gsc-rebuild`. Check the target architecture
  and artifact hashes out of band. Use the version compatible with the recovered
  database, rather than upgrading during disaster recovery.
- Use [Controller setup](CONTROLLER_SETUP.md) to review a redacted plan, re-enroll
  systemd credentials from the operator's secret store and prepare TLS files.
  Do not assume encrypted credentials from the old machine decrypt on the new
  one. Preserve existing idempotency key material needed for replay; don't
  generate a replacement key merely because the machine changed.
- Prepare a private local directory with reviewed, pinned `velocity/` and
  `lobby/` install trees and corresponding `velocity.service` and
  `paper-lobby.service` unit files. Use only real files/directories, no symlinks,
  world backups, keys, forwarding secrets or live credentials. Units must use the
  matching dedicated users and `/srv/gsc-host/<name>` working directories.
  Choose a Debian Java package compatible with your pinned builds.
- For recovery, obtain an independently readable off-host backup containing a
  consistent controller database and any required controller state, plus the
  lobby world and configuration. Take the controller backup with
  [`controller state-snapshot`](#snapshot-the-controller-state), never a raw
  copy of a live bbolt file.
  Keep proxy/lobby configuration and secret recovery instructions with the
  private recovery kit. Test that kit on an isolated VM using synthetic data.

## Snapshot the controller state

Stop the controller service first. Then, as root or the controller's account,
write a snapshot to a private directory:

```sh
controller state-snapshot --config /etc/gameserver-controller/controller.yaml \
  --output /path/to/private/controller.snapshot
```

The command refuses to run while a controller has the database open. It does not
change the database, and never replaces an existing file. It writes two files:

- `controller.snapshot`: a complete copy of the state database.
- `controller.snapshot.json`: the manifest, with the time, SHA-256, size,
  database schema, operation counts, controller revision and the SHA-256 of the
  configuration. It is written last, so a snapshot without a manifest is
  incomplete.

If the command fails, crashes or hangs, do not use any file it wrote, and try
again with a new output path. A badly damaged database can crash or hang the
check itself.

Keep the controller stopped until the command ends. Then start it again and copy
both files off the host. Check the copy there, and again before you restore it:

```sh
controller state-verify --snapshot /path/to/copy/controller.snapshot
```

This compares the checksum, then checks the page structure, the operations and
their lock and idempotency indexes. It does not decode the other records, such
as server definitions, capacity reservations and API keys, or compare the
manifest's time, controller revision and configuration checksum with anything.
Use a controller build with the snapshot's database schema: `state-verify` in any
other build refuses it, although a newer controller may upgrade the database when
it starts.

Limits:

- The manifest detects damage, not tampering: someone who can change both files
  can make them match. Protect the copies like the database itself. They hold
  operation history, server definitions and approvals.
- Some damage to the original database can go unnoticed, and the snapshot copies
  it. If the newest of bbolt's two header pages is damaged, the older one is
  used and the last change is missing. Damage inside the file can also hide
  records, such as API keys, without an error.
- The snapshot has no provider credentials, idempotency keys or configuration
  file. Keep those separately in the recovery kit. It does hold the records that
  verify API keys, but not the keys themselves.
- Restoring a snapshot also restores its security state. An API key or approval
  revoked after the snapshot works again until it expires, and an approval used
  after it counts as unused. `controller-setup keys list` and `approvals list`
  show what the restored database holds, but not what was revoked or used after
  the snapshot. Keep an off-host list of the ID of each key you revoke, and take
  a new snapshot after every revocation.
  [Step 3 of the restore](#restore-and-cut-over-manually) uses that list.
- Later changes are missing from the snapshot. An operation that has finished
  since can look unfinished and resume, and a newer VM or capacity reservation
  can be absent. Treat a missing record as unknown, not as proof that nothing
  happened.
- Taking a snapshot of a running controller, scheduling, encryption and upload are
  not implemented.

## Example playbook

Save the YAML below as `rebuild-host.yml` in a private operator checkout. Set
`expected_machine_id` to the new VM's `/etc/machine-id` using a separately
verified console. Set `host_bundle_dir` to the local install tree above and
`java_package` to the compatible package. Use SSH host key verification. The
opt-in `allow_host_rebuild` is an extra guard, not a substitute for checking the
inventory and the host. Only run it on a fresh or partially staged replacement.
The playbook invokes the existing GSC installer, withholds service activation
and doesn't touch provider resources, backups, DNS or firewall rules.

```yaml
---
- name: Stage a replacement GSC and Minecraft edge host
  hosts: always_on_replacement
  become: true
  any_errors_fatal: true
  vars:
    edge_services:
      - { name: velocity, user: gsc-velocity, unit: velocity.service }
      - { name: lobby, user: gsc-lobby, unit: paper-lobby.service }
  tasks:
    - name: Require one explicit Debian replacement target
      ansible.builtin.assert:
        that:
          - allow_host_rebuild | default(false) | bool
          - ansible_play_hosts_all | length == 1
          - ansible_facts['distribution'] == 'Debian'
          - ansible_facts['service_mgr'] == 'systemd'
          - ansible_facts['machine_id'] == expected_machine_id
          - host_bundle_dir is defined
          - java_package is defined

    - name: Inspect existing services
      ansible.builtin.service_facts:

    - name: Refuse a running or enabled installation
      ansible.builtin.assert:
        that:
          - ansible_facts.services.get(item, {}).get('state', '') in ['', 'stopped']
          - ansible_facts.services.get(item, {}).get('status', '') in ['', 'disabled']
      loop:
        - gameserver-controller.service
        - velocity.service
        - paper-lobby.service

    - name: Ensure the selected Java package is installed
      ansible.builtin.apt:
        name: "{{ java_package }}"
        state: present
        update_cache: true
        cache_valid_time: 3600
        policy_rc_d: 101

    - name: Create dedicated proxy and lobby users
      ansible.builtin.user:
        name: "{{ item.user }}"
        system: true
        create_home: false
        shell: /usr/sbin/nologin
      loop: "{{ edge_services }}"

    - name: Create working directories
      ansible.builtin.file:
        path: "/srv/gsc-host/{{ item.name }}"
        state: directory
        owner: "{{ item.user }}"
        mode: '0750'
      loop: "{{ edge_services }}"

    - name: Install proxy and lobby files without replacing existing files
      ansible.builtin.copy:
        src: "{{ host_bundle_dir }}/{{ item.name }}/"
        dest: "/srv/gsc-host/{{ item.name }}/"
        owner: "{{ item.user }}"
        mode: preserve
        force: false
      loop: "{{ edge_services }}"

    - name: Install reviewed service units without replacing existing files
      ansible.builtin.copy:
        src: "{{ host_bundle_dir }}/{{ item.unit }}"
        dest: "/etc/systemd/system/{{ item.unit }}"
        owner: root
        group: root
        mode: '0644'
        force: false
      loop: "{{ edge_services }}"

    - name: Install the controller with the supported local setup tool
      ansible.builtin.command:
        argv:
          - /root/gsc-rebuild/controller-setup
          - apply
          - --config
          - /root/gsc-rebuild/controller.yaml
          - --binary
          - /root/gsc-rebuild/controller
          - --confirm
          - INSTALL-GAMESERVER-CONTROLLER
      when: not ansible_check_mode

    - name: Reload units without enabling or starting services
      ansible.builtin.systemd_service:
        daemon_reload: true
      when: not ansible_check_mode
```

Run `ansible-playbook -i inventory.ini rebuild-host.yml --syntax-check` first.
Run the actual play only against the isolated, verified replacement. Review its
changes and verify the installed units and artifacts against the kit before any
activation. A syntax check or staged install is not a recovery test.

## Restore and cut over manually

1. Block incoming control traffic and keep destructive automation off. Confirm
   the old controller cannot reach providers or storage, including if its VM
   returns. An unreachable VM alone is not proof. Isolate or power it off through
   the provider, or invalidate its write credentials, before giving the new
   controller write access.
2. With services stopped, restore the verified controller state into the paths
   from the reviewed configuration, and restore the verified lobby world to its
   configured data path. Run `controller state-verify` on the snapshot first, and
   copy it to the database path without its manifest. Check checksums, ownership
   and modes. Restore private proxy/lobby secrets separately. For a first install,
   skip restoring state.
3. Restore the reviewed firewall and forwarding settings before opening ingress.
   Smoke-test lobby and proxy privately. Before starting the controller, check
   that the host's clock is right: the lists use it to decide what has expired.
   Use the controller build that matches the snapshot, and run `keys list` and
   `approvals list` from [Controller setup](CONTROLLER_SETUP.md) on the restored
   database. Then:
   - Revoke every approval shown as `active` or `bound`. It may have been used
     or revoked after the snapshot. An unfinished destroy or restore that still
     needs its approval can then stop in `needs_operator` and keep its server
     locked. A new approval works only for a new request, and no command can
     resume those two operations yet. Before you revoke, note each
     `bound_operation_id` and check at the provider what that operation did.
   - Revoke every key on your off-host list that is not shown as `revoked`,
     whenever you revoked it. A key reported as not found is not in this database
     and cannot be used. If your list may be incomplete, revoke every `active`
     key and issue new ones.
   - Run both lists again and check the result. If a list fails, do not start the
     controller.

   Inspect recovered controller state and compare instance
   identities and outstanding operations to current provider evidence before
   accepting work. Starting GSC can resume persisted operations: validate
   startup against staging or non-mutating access first, and stop if the backup
   is stale or ownership/outcomes are unclear. Never replay ambiguous
   provisioning with a fresh request.
4. Only after confirming one active controller, verified readiness and correct
   routing, enable the reviewed services and switch traffic. Test a lobby join,
   state inspection and expected routing. Don't turn on automatic VM deletion
   as part of recovery. Record which backup was restored and the time to recover.

No automated failover, live deployment or production support claim is implied.
