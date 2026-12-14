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
  lobby world and configuration. Take controller backups with the service stopped
  or a supported consistent snapshot, never a raw copy of a live bbolt file.
  Keep proxy/lobby configuration and secret recovery instructions with the
  private recovery kit. Test that kit on an isolated VM using synthetic data.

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
   configured data path. Check checksums, ownership and modes. Restore private
   proxy/lobby secrets separately. For a first install, skip restoring state.
3. Restore the reviewed firewall and forwarding settings before opening ingress.
   Smoke-test lobby and proxy privately. Inspect recovered controller state and
   compare instance identities and outstanding operations to current provider
   evidence before accepting work. Starting GSC can resume persisted operations:
   validate startup against staging or non-mutating access first, and stop if the
   backup is stale or ownership/outcomes are unclear. Never replay ambiguous
   provisioning with a fresh request.
4. Only after confirming one active controller, verified readiness and correct
   routing, enable the reviewed services and switch traffic. Test a lobby join,
   state inspection and expected routing. Don't turn on automatic VM deletion
   as part of recovery. Record which backup was restored and the time to recover.

No automated failover, live deployment or production support claim is implied.
