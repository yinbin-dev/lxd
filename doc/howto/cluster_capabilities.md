(cluster-capabilities)=
# How to use capability-based placement

Capability-based placement puts an instance only on a cluster member that has the hardware that the instance needs.
Placement reads the need from the devices and the limits of the instance.
It also divides the CPUs of each member into pools and gives dedicated CPUs to the instances that ask for them.

```{note}
Capability-based placement is a feature preview. Enable it with the `capability_placement` feature preview on each cluster member and on the client (see {ref}`howto-snap-configure-feature-previews`).
```

## Upgrade a cluster

LXD divides the CPUs of a member into pools when the member joins, or at the first start of the daemon with the feature preview enabled.
Placement does not give a CPU count or a cpuset to a member without this division.

1. Enable the `capability_placement` feature preview on each member.
1. Restart the daemon of each member.
1. Run `lxc cluster capability list` and make sure that each member shows its CPU pools.

## Set the CPU pools of a member

Each member has four CPU pools:

Excluded
: The CPUs in `resources.cpu.exclude`. LXD never uses them.

Reserved
: One whole core for the LXD daemon, on a member with 16 or more CPUs that are not excluded.

Dedicated
: CPUs that one instance holds at a time. `resources.cpu.dedicated` sets the target percentage (default `50`).

Shared
: CPUs that many instances use. `resources.cpu.shared.overcommit` sets the average number of assignments for each shared CPU (default `1`).

LXD keeps physical cores whole and puts the difference in the shared pool.
A change to these keys applies only to an evacuated member, at its next daemon start:

1. Evacuate the member: `lxc cluster evacuate <member>`.
1. Set the keys: `lxc cluster set <member> resources.cpu.dedicated=60`.
1. Restart the daemon of the member.
1. Restore the member: `lxc cluster restore <member>`.

`resources.cpu.dedicated.reserve` (default `50`) keeps a part of the dedicated pool for `limits.cpu.pool=dedicated` requests.
A change to this key applies from the next placement.

## Set core scheduling

Core scheduling lets the two threads of a core run the tasks of only one instance at the same time.
It prevents attacks between instances through the parts that the two threads of a core share, but a thread can stay idle.
Each CPU pool of a member has its own setting:

`resources.cpu.dedicated.core_scheduling` (default `true`)
: Each instance in the dedicated pool gets its own cookie. All QEMU threads of a virtual machine share the cookie of its vCPUs.

`resources.cpu.shared.core_scheduling` (default `false`)
: The virtual machines of one project in the shared pool share one cookie. Each container gets its own cookie.

When the instances of tenants that do not trust each other use the shared pool, set `resources.cpu.shared.core_scheduling=true` or disable SMT on the host.
A change applies at the next start of an instance:

    lxc cluster set <member> resources.cpu.shared.core_scheduling=true

## Request dedicated CPUs

Set `limits.cpu` to a CPU count and `limits.cpu.pool` to a pool:

    lxc launch ubuntu:24.04 c1 -c limits.cpu=8 -c limits.cpu.pool=dedicated

`shared` (default)
: CPUs from the shared pool of the member.

`dedicated`
: CPUs that no other instance uses. Placement fails when no member has sufficient free dedicated CPUs.

`prefer_dedicated`
: Dedicated CPUs when a member has them above its reserve, and shared CPUs if not.

A `limits.cpu` cpuset cannot use `dedicated` or `prefer_dedicated`.

With the feature preview, a `limits.cpu` count must be even, so that an instance gets whole cores on a host with two threads in each core.
A virtual machine without `limits.cpu` gets 2 vCPUs.
A cpuset can name an odd number of CPUs.

Placement takes the dedicated CPUs of an instance from as few cache domains as possible: first one last-level cache, then as few L2 caches as possible, then whole cores.
A shared instance with `limits.cpu.pin_strategy=auto` gets its CPUs in the same way, from the shared CPUs with the least load.
A shared virtual machine without pins runs on all shared CPUs of its NUMA nodes, and the kernel selects the CPU of each vCPU.

## Require or prefer a GPU or an accelerated NIC

A `gpu` device and a `nic` device with `acceleration` are required by default.
Placement puts the instance only on a member with a free matching unit.

Set `required=false` to make the device preferred:

    lxc config device add c1 gpu0 gpu gputype=physical required=false

When no member can supply the unit, placement puts the instance on a member without it.
LXD then sets `volatile.gpu0.unmet=true`.
LXD does not attach a GPU without a unit, and a NIC without a unit starts without acceleration.
Use a preferred GPU only for software that can run without a GPU.

`instances.placement.gpu.reserve` and `instances.placement.nic.acceleration.reserve` (default `50`) keep a part of the units of the cluster for required devices.

## How placement selects the member

Placement removes each member that cannot supply each required device and the CPUs.
A placement group then narrows the candidates further. It never adds a member that cannot supply the capability.
Among the remaining members of the best tier of the placement group, placement prefers, in this order:

1. Dedicated CPUs, for a `prefer_dedicated` request.
1. All CPUs and devices of the instance on one NUMA node.
1. The most CPUs on the NUMA node of a required GPU.
1. Preferred accelerated NICs with a unit.
1. Preferred GPUs with a unit.
1. For an instance without a GPU, a member without a free GPU.
1. The member with the least load.

## Start and stop an instance

`lxc launch` and `lxc init` claim the units on the member that placement selects.
`lxc copy`, `lxc import`, `lxd recover`, and a migration of a stopped instance from a different server claim no units.
The first start of such an instance claims the units on its member.
A start claims the units on the member of the instance, and a reboot of the instance and `lxc restart` keep the units.
When the member cannot supply a required unit, the start fails.
Free units on the member, or move the instance to a member with free units.
LXD never starts an instance on a different member.

A stopped instance keeps its units for the time that `instances.placement.claim.expiry` sets.
The default is `24H`.
A start in that time uses the units that the instance holds.
After that time, the member releases the units, and the next start claims units again on the same member.
To release the units of stopped instances when they stop, set the key to `0`:

    lxc config set instances.placement.claim.expiry=0

The `lxd_placement_claim_holds` metric shows the stopped instances of a member that hold units.

During a host shutdown and the autostart that follows, the member gets no new instances.
Thus, the instances that start again get their units back.
`lxc cluster list` shows the message `No new instances while instances start or stop` for such a member.

## Change the configuration of an instance

A change to the devices or the limits of a running instance claims and releases units on the member of the instance.
When the member cannot supply a required unit, LXD rejects the change.
You cannot add a GPU or an accelerated NIC to a running instance, and a running virtual machine cannot move to a different CPU pool.
Stop the instance first.
A change to a stopped instance releases the units that the new configuration drops, and the next start claims the units that it adds.

## Change a profile

A profile change claims, in one step, the units that it adds to each running instance that uses the profile, on all members.
When one running instance cannot get its units, or cannot apply the change while it runs, LXD rejects the full change.
The error names that instance.
A stopped instance releases the units that the change drops, and gets the units that the change adds at its next start.

The live change of the CPUs of a running instance can still fail after LXD saves the profile, for example when QEMU cannot add the CPUs.
The instance then holds CPUs that its guest does not use.
LXD records the warning `The guest of the instance does not use all CPUs of its claim`, and applies the CPUs again at most five times in 31 minutes.
A start, a stop, a move, or a configuration change of the instance that succeeds removes the warning.
To correct the instance yourself, restart it or revert the profile change.

## Move an instance

A move of a running instance claims the units on the target member before the instance moves, with the configuration that the instance has after the move.
When the move fails, the target member releases the units within one minute.
A move of a stopped instance that holds its units also claims on the target member, and the instance keeps its units for the remaining time.

If a live migration stops after the guest started on the target member, the guest can run on a member that the instance does not show as its location.
LXD then keeps the units of the guest, and records the warning `The guest of the instance runs on a member that its instance row does not name`.
Stop the guest on the target member to correct the instance.

## Set alerts

Use these Prometheus alert rules for the {ref}`capability-placement-metrics`:

```yaml
groups:
  - name: lxd-capability-placement
    rules:
      - alert: LXDCapabilityApplyFailed
        expr: lxd_capability_apply_failed_cpus > 0
        for: 45m
        annotations:
          summary: "{{ $labels.project }}/{{ $labels.name }} holds {{ $value }} CPUs that its guest does not use"
          description: "Restart the instance, or revert the profile change."
      - alert: LXDCapabilityMoveIncomplete
        expr: lxd_capability_move_incomplete > 0
        annotations:
          summary: "The guest of {{ $labels.project }}/{{ $labels.name }} runs on a member that the instance does not show as its location"
      - alert: LXDCapabilityPlacementFailures
        expr: increase(lxd_placement_capability_failures_total[1h]) > 0
        annotations:
          summary: "Placements failed for lack of {{ $labels.resource_type }} capacity"
      - alert: LXDCPUPoolFragmented
        expr: lxd_cpu_split_instances{reason=~"fragmentation|balance"} > 0
        for: 1h
        annotations:
          summary: "{{ $value }} {{ $labels.pool }} instances do not keep cache locality at level {{ $labels.level }}"
          description: "The free CPUs of the pool are in small parts. Move instances to a different member, or restart them."
```

The `for` time of the first rule is longer than the 31 minutes of the retries.
Thus, the alert fires only for a fault that the retries do not correct.

## Show the inventory

    lxc cluster capability list

The command shows the GPU, accelerated NIC, and shared CPU inventory of each member, and the CPUs of each pool.
`GET /1.0/cluster/capabilities` returns the same data.

## Related topics

* {ref}`cluster-placement-groups`
* {ref}`devices-gpu`
* {ref}`devices-nic`
