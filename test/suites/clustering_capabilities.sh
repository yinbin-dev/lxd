test_clustering_capabilities() {
  local err_msg

  sub_test "Without the capability_placement preview, the server hides the extension and the endpoint"
  case ",${LXD_FEATURES:-}," in
    *,capability_placement,*)
      echo "==> SKIP: The standalone test daemon runs with the capability_placement preview"
      ;;
    *)
      LXD_DIR="${LXD_INITIAL_DIR}" lxc query /1.0 | jq --exit-status '.api_extensions | index("cluster_member_capabilities") == null'
      if err_msg="$(LXD_DIR="${LXD_INITIAL_DIR}" lxc query /1.0/cluster/capabilities 2>&1)"; then
        echo "ERROR: The capabilities endpoint answered without the preview"
        exit 1
      fi

      [[ "${err_msg}" == *"Not Found"* ]]
      ;;
  esac

  # The daemons of this suite and the client run with the capability_placement feature preview.
  local LXD_FEATURES="${LXD_FEATURES:-}"
  enable_feature_preview capability_placement

  spawn_lxd_and_bootstrap_cluster

  local cert
  cert="$(cert_to_yaml "${LXD_ONE_DIR}/cluster.crt")"

  spawn_lxd_and_join_cluster "${cert}" 2 1 "${LXD_ONE_DIR}"

  # The sections before the claim hold section run without a claim hold: a stop releases the claim.
  LXD_DIR="${LXD_ONE_DIR}" lxc config set instances.placement.claim.expiry=0

  sub_test "Each member has a CPU classification and a shared pool"
  LXD_DIR="${LXD_ONE_DIR}" lxc query /1.0/cluster/capabilities > "${TEST_DIR}/capabilities.json"
  jq --exit-status 'length == 2' "${TEST_DIR}/capabilities.json"
  for member in node1 node2; do
    jq --exit-status --arg m "${member}" '.[] | select(.member == $m) | .cpus | length > 0' "${TEST_DIR}/capabilities.json"
    jq --exit-status --arg m "${member}" '.[] | select(.member == $m) | .resources | map(select(.type == "cpu_shared")) | length > 0' "${TEST_DIR}/capabilities.json"
  done
  LXD_DIR="${LXD_ONE_DIR}" lxc cluster capability list | grep -wF cpu_shared

  # The two members classify the CPUs of the same host. The dedicated pool gets half of the physical cores.
  local dedicated
  dedicated="$(jq --exit-status '[.[] | select(.member == "node1") | .cpus[] | select(.pool == "cpu_dedicated")] | length' "${TEST_DIR}/capabilities.json")"
  if [ "${dedicated}" -lt 2 ]; then
    echo "==> SKIP: The members have fewer than 2 dedicated CPUs, the host needs at least 4 CPUs"
    _clustering_capabilities_teardown
    return
  fi

  sub_test "A dedicated request holds a dedicated CPU only while the instance runs"
  LXD_DIR="${LXD_ONE_DIR}" ensure_import_testimage
  LXD_DIR="${LXD_ONE_DIR}" lxc init testimage c-init -c limits.cpu=2 -c limits.cpu.pool=dedicated
  _clustering_capabilities_assert_held "" 0
  LXD_DIR="${LXD_ONE_DIR}" lxc delete c-init

  LXD_DIR="${LXD_ONE_DIR}" lxc launch testimage c-dedicated -c limits.cpu=2 -c limits.cpu.pool=dedicated
  local location
  location="$(LXD_DIR="${LXD_ONE_DIR}" lxc list -f csv -c L c-dedicated)"
  _clustering_capabilities_assert_held "${location}" 2
  LXD_DIR="${LXD_ONE_DIR}" lxc restart --force c-dedicated
  _clustering_capabilities_assert_held "${location}" 2
  LXD_DIR="${LXD_ONE_DIR}" lxc stop --force c-dedicated
  _clustering_capabilities_assert_held "" 0
  LXD_DIR="${LXD_ONE_DIR}" lxc start c-dedicated
  _clustering_capabilities_assert_held "${location}" 2

  sub_test "A gpu added to a running instance is rejected"
  if err_msg="$(LXD_DIR="${LXD_ONE_DIR}" lxc config device add c-dedicated gpu0 gpu gputype=physical required=false 2>&1)"; then
    echo "ERROR: A gpu device was added to a running instance"
    exit 1
  fi

  [[ "${err_msg}" == *'Device "gpu0" cannot be added to a running instance with capability placement'* ]]

  LXD_DIR="${LXD_ONE_DIR}" lxc delete --force c-dedicated
  _clustering_capabilities_assert_held "" 0

  sub_test "A shared request holds shared capacity while the instance runs"
  LXD_DIR="${LXD_ONE_DIR}" lxc launch testimage c-shared -c limits.cpu=2
  LXD_DIR="${LXD_ONE_DIR}" lxc query /1.0/cluster/capabilities | jq --exit-status '[.[] | .resources[] | select(.type == "cpu_shared") | .used] | add == 2'
  LXD_DIR="${LXD_ONE_DIR}" lxc stop --force c-shared
  LXD_DIR="${LXD_ONE_DIR}" lxc query /1.0/cluster/capabilities | jq --exit-status '[.[] | .resources[] | select(.type == "cpu_shared") | .used] | add == 0'
  LXD_DIR="${LXD_ONE_DIR}" lxc delete c-shared

  sub_test "A request that no member can hold fails"
  if LXD_DIR="${LXD_ONE_DIR}" lxc init testimage c-too-big -c limits.cpu=4096 -c limits.cpu.pool=dedicated; then
    echo "ERROR: A dedicated request larger than each member was placed"
    exit 1
  fi

  sub_test "An odd CPU count is rejected"
  if err_msg="$(LXD_DIR="${LXD_ONE_DIR}" lxc init testimage c-odd -c limits.cpu=3 2>&1)"; then
    echo "ERROR: An odd CPU count was accepted"
    exit 1
  fi

  [[ "${err_msg}" == *"The CPU count must be even"* ]]

  sub_test "limits.cpu.pool=dedicated with a cpuset is rejected"
  if LXD_DIR="${LXD_ONE_DIR}" lxc init testimage c-cpuset -c limits.cpu=0-1 -c limits.cpu.pool=dedicated; then
    echo "ERROR: A cpuset with a dedicated pool was accepted"
    exit 1
  fi

  # The vendor ffff matches no GPU, so no member has a free unit for these devices.
  sub_test "A preferred GPU without a free unit records volatile.<name>.unmet at start"
  LXD_DIR="${LXD_ONE_DIR}" lxc init testimage c-preferred
  LXD_DIR="${LXD_ONE_DIR}" lxc config device add c-preferred gpu0 gpu gputype=physical vendorid=ffff required=false
  LXD_DIR="${LXD_ONE_DIR}" lxc start c-preferred
  [ "$(LXD_DIR="${LXD_ONE_DIR}" lxc config get c-preferred volatile.gpu0.unmet)" = "true" ]
  LXD_DIR="${LXD_ONE_DIR}" lxc delete --force c-preferred

  sub_test "A required GPU without a free unit fails the start"
  LXD_DIR="${LXD_ONE_DIR}" lxc init testimage c-required
  LXD_DIR="${LXD_ONE_DIR}" lxc config device add c-required gpu0 gpu gputype=physical vendorid=ffff
  if LXD_DIR="${LXD_ONE_DIR}" lxc start c-required; then
    echo "ERROR: An instance started without a unit for its required GPU"
    exit 1
  fi

  LXD_DIR="${LXD_ONE_DIR}" lxc delete c-required

  sub_test "A profile change that a running instance cannot claim fails, and the profile does not change"
  LXD_DIR="${LXD_ONE_DIR}" lxc profile create p-cpu
  LXD_DIR="${LXD_ONE_DIR}" lxc profile set p-cpu limits.cpu=2 limits.cpu.pool=dedicated
  LXD_DIR="${LXD_ONE_DIR}" lxc launch testimage c-profile --target node1 -p default -p p-cpu
  if LXD_DIR="${LXD_ONE_DIR}" lxc profile set p-cpu limits.cpu=4096; then
    echo "ERROR: A profile change that a running instance cannot claim was saved"
    exit 1
  fi

  [ "$(LXD_DIR="${LXD_ONE_DIR}" lxc profile get p-cpu limits.cpu)" = "2" ]
  _clustering_capabilities_assert_held node1 2

  if [ "${dedicated}" -lt 4 ]; then
    echo "==> SKIP: The members have fewer than 4 dedicated CPUs, a profile change to 4 dedicated CPUs needs at least 8 CPUs"
  else
    sub_test "A profile change that adds CPUs to a running instance claims them"
    LXD_DIR="${LXD_ONE_DIR}" lxc profile set p-cpu limits.cpu=4
    _clustering_capabilities_assert_held node1 4
    if LXD_DIR="${LXD_ONE_DIR}" lxc query /1.0/metrics | grep -F 'lxd_capability_apply_failed_cpus{'; then
      echo "ERROR: A guest that got its CPUs has a series of lxd_capability_apply_failed_cpus"
      exit 1
    fi

    sub_test "A move of a running instance claims on the target and releases on the source"
    LXD_DIR="${LXD_ONE_DIR}" lxc move c-profile --target node2 --stateless
    [ "$(LXD_DIR="${LXD_ONE_DIR}" lxc list -f csv -c L c-profile)" = "node2" ]
    _clustering_capabilities_assert_held node1 0
    _clustering_capabilities_assert_held node2 4
  fi

  sub_test "A stopped instance does not block a profile change, and its next start fails without a free unit"
  LXD_DIR="${LXD_ONE_DIR}" lxc stop --force c-profile
  LXD_DIR="${LXD_ONE_DIR}" lxc profile set p-cpu limits.cpu=4096
  if LXD_DIR="${LXD_ONE_DIR}" lxc start c-profile; then
    echo "ERROR: An instance started without the CPUs of its profile"
    exit 1
  fi

  LXD_DIR="${LXD_ONE_DIR}" lxc delete c-profile
  LXD_DIR="${LXD_ONE_DIR}" lxc profile delete p-cpu

  sub_test "The resources.cpu.* member keys are validated"
  if err_msg="$(LXD_DIR="${LXD_ONE_DIR}" lxc cluster set node1 resources.cpu.dedicated=101 2>&1)"; then
    echo "ERROR: A dedicated pool of more than 100 percent was accepted"
    exit 1
  fi

  [[ "${err_msg}" == *'Invalid cluster configuration key "resources.cpu.dedicated" value'* ]]
  if err_msg="$(LXD_DIR="${LXD_ONE_DIR}" lxc cluster set node1 resources.cpu.dedicated=60 resources.cpu.shared=30 2>&1)"; then
    echo "ERROR: Pool percentages with a sum other than 100 were accepted"
    exit 1
  fi

  [[ "${err_msg}" == *'The sum of "resources.cpu.dedicated" and "resources.cpu.shared" must be 100'* ]]
  if err_msg="$(LXD_DIR="${LXD_ONE_DIR}" lxc cluster set node1 resources.cpu.shared.overcommit=many 2>&1)"; then
    echo "ERROR: An overcommit that is not a number was accepted"
    exit 1
  fi

  [[ "${err_msg}" == *'Invalid cluster configuration key "resources.cpu.shared.overcommit" value'* ]]
  LXD_DIR="${LXD_ONE_DIR}" lxc cluster set node1 resources.cpu.dedicated=60 resources.cpu.shared=40
  [ "$(LXD_DIR="${LXD_ONE_DIR}" lxc cluster get node1 resources.cpu.dedicated)" = "60" ]
  LXD_DIR="${LXD_ONE_DIR}" lxc cluster unset node1 resources.cpu.dedicated
  LXD_DIR="${LXD_ONE_DIR}" lxc cluster unset node1 resources.cpu.shared

  sub_test "The core scheduling keys of the CPU pools are validated"
  if err_msg="$(LXD_DIR="${LXD_ONE_DIR}" lxc cluster set node1 resources.cpu.shared.core_scheduling=maybe 2>&1)"; then
    echo "ERROR: A core scheduling key that is not a boolean was accepted"
    exit 1
  fi

  [[ "${err_msg}" == *'Invalid cluster configuration key "resources.cpu.shared.core_scheduling" value'* ]]

  if ! grep -qF "core scheduling: yes" "${LXD_ONE_DIR}/lxd.log"; then
    echo "==> SKIP: The host has no core scheduling, the cookies of the CPU pools need SMT"
  else
    sub_test "Core scheduling is on in the dedicated pool and off in the shared pool by default"
    LXD_DIR="${LXD_ONE_DIR}" lxc launch testimage c-core-dedicated --target node1 -c limits.cpu=2 -c limits.cpu.pool=dedicated
    LXD_DIR="${LXD_ONE_DIR}" lxc launch testimage c-core-shared --target node1 -c limits.cpu=2
    [ "$(_clustering_capabilities_core_cookie c-core-dedicated)" != "0" ]
    [ "$(_clustering_capabilities_core_cookie c-core-shared)" = "0" ]

    sub_test "The core scheduling keys apply at the next start of an instance"
    LXD_DIR="${LXD_ONE_DIR}" lxc cluster set node1 resources.cpu.dedicated.core_scheduling=false resources.cpu.shared.core_scheduling=true
    [ "$(_clustering_capabilities_core_cookie c-core-dedicated)" != "0" ]
    LXD_DIR="${LXD_ONE_DIR}" lxc restart --force c-core-dedicated c-core-shared
    [ "$(_clustering_capabilities_core_cookie c-core-dedicated)" = "0" ]
    [ "$(_clustering_capabilities_core_cookie c-core-shared)" != "0" ]

    LXD_DIR="${LXD_ONE_DIR}" lxc delete --force c-core-dedicated c-core-shared
    LXD_DIR="${LXD_ONE_DIR}" lxc cluster unset node1 resources.cpu.dedicated.core_scheduling
    LXD_DIR="${LXD_ONE_DIR}" lxc cluster unset node1 resources.cpu.shared.core_scheduling
  fi

  sub_test "A prefer_dedicated request gets dedicated CPUs above the reserve of the member, and shared CPUs if not"
  LXD_DIR="${LXD_ONE_DIR}" lxc cluster set node1 resources.cpu.dedicated.reserve=0
  LXD_DIR="${LXD_ONE_DIR}" lxc launch testimage c-prefer --target node1 -c limits.cpu=2 -c limits.cpu.pool=prefer_dedicated
  _clustering_capabilities_assert_held node1 2
  LXD_DIR="${LXD_ONE_DIR}" lxc delete --force c-prefer
  LXD_DIR="${LXD_ONE_DIR}" lxc cluster set node1 resources.cpu.dedicated.reserve=100
  LXD_DIR="${LXD_ONE_DIR}" lxc launch testimage c-prefer --target node1 -c limits.cpu=2 -c limits.cpu.pool=prefer_dedicated
  _clustering_capabilities_assert_held node1 0
  LXD_DIR="${LXD_ONE_DIR}" lxc query /1.0/cluster/capabilities | jq --exit-status '[.[] | select(.member == "node1") | .resources[] | select(.type == "cpu_shared") | .used] | add == 2'
  LXD_DIR="${LXD_ONE_DIR}" lxc delete --force c-prefer
  LXD_DIR="${LXD_ONE_DIR}" lxc cluster unset node1 resources.cpu.dedicated.reserve

  sub_test "A move to a cluster group selects the target with placement, and claims on the target"
  LXD_DIR="${LXD_ONE_DIR}" lxc launch testimage c-group --target node1 -c limits.cpu=2 -c limits.cpu.pool=dedicated
  LXD_DIR="${LXD_ONE_DIR}" lxc move c-group --target @default --stateless
  [ "$(LXD_DIR="${LXD_ONE_DIR}" lxc list -f csv -c sL c-group)" = "RUNNING,node2" ]
  _clustering_capabilities_assert_held node1 0
  _clustering_capabilities_assert_held node2 2
  LXD_DIR="${LXD_ONE_DIR}" lxc delete --force c-group

  sub_test "An evacuation moves the claim of a running instance, and a restore moves the claim back"
  LXD_DIR="${LXD_ONE_DIR}" lxc launch testimage c-evacuate --target node2 -c limits.cpu=2 -c limits.cpu.pool=dedicated
  LXD_DIR="${LXD_ONE_DIR}" lxc cluster evacuate node2 --yes
  [ "$(LXD_DIR="${LXD_ONE_DIR}" lxc list -f csv -c sL c-evacuate)" = "RUNNING,node1" ]
  _clustering_capabilities_assert_held node1 2
  _clustering_capabilities_assert_held node2 0
  LXD_DIR="${LXD_ONE_DIR}" lxc cluster restore node2 --force
  [ "$(LXD_DIR="${LXD_ONE_DIR}" lxc list -f csv -c sL c-evacuate)" = "RUNNING,node2" ]
  _clustering_capabilities_assert_held node1 0
  _clustering_capabilities_assert_held node2 2

  # The restore sets the placement hold of the member while its instances start again, and clears it at the end.
  LXD_DIR="${LXD_ONE_DIR}" lxc query /1.0/cluster/members/node2 | jq --exit-status '.message == "Fully operational"'
  LXD_DIR="${LXD_ONE_DIR}" lxc delete --force c-evacuate

  sub_test "lxc init claims, and a stopped instance keeps its claim while its claim hold lasts"
  LXD_DIR="${LXD_ONE_DIR}" lxc config set instances.placement.claim.expiry=24H
  LXD_DIR="${LXD_ONE_DIR}" lxc init testimage c-hold --target node1 -c limits.cpu=2 -c limits.cpu.pool=dedicated
  _clustering_capabilities_assert_held node1 2
  LXD_DIR="${LXD_ONE_DIR}" lxc start c-hold
  LXD_DIR="${LXD_ONE_DIR}" lxc stop --force c-hold
  _clustering_capabilities_assert_held node1 2

  sub_test "A config change of a stopped instance releases the units that it drops"
  LXD_DIR="${LXD_ONE_DIR}" lxc config set c-hold limits.cpu.pool=shared
  _clustering_capabilities_assert_held node1 0
  LXD_DIR="${LXD_ONE_DIR}" lxc config set c-hold limits.cpu.pool=dedicated
  LXD_DIR="${LXD_ONE_DIR}" lxc start c-hold
  LXD_DIR="${LXD_ONE_DIR}" lxc stop --force c-hold
  _clustering_capabilities_assert_held node1 2

  sub_test "A cold move of an instance with a claim hold claims on the target"
  LXD_DIR="${LXD_ONE_DIR}" lxc move c-hold --target node2
  _clustering_capabilities_assert_held node1 0
  _clustering_capabilities_assert_held node2 2

  sub_test "The member releases the claim when the claim hold expires, and the next start claims on the same member"
  LXD_DIR="${LXD_ONE_DIR}" lxc config set instances.placement.claim.expiry=0
  local released=0
  for _ in $(seq 90); do
    if _clustering_capabilities_assert_held node2 0; then
      released=1
      break
    fi

    sleep 1
  done

  [ "${released}" = "1" ]
  LXD_DIR="${LXD_TWO_DIR}" lxc query /1.0/metrics | grep -xF 'lxd_placement_claim_hold_expired_total 1'
  LXD_DIR="${LXD_ONE_DIR}" lxc start c-hold
  [ "$(LXD_DIR="${LXD_ONE_DIR}" lxc list -f csv -c L c-hold)" = "node2" ]
  _clustering_capabilities_assert_held node2 2
  LXD_DIR="${LXD_ONE_DIR}" lxc delete --force c-hold
  _clustering_capabilities_assert_held node2 0

  sub_test "The capacity gauges are in the metrics"
  LXD_DIR="${LXD_ONE_DIR}" lxc query /1.0/metrics | grep -F 'lxd_capability_units_total{resource_type="cpu_shared"}'
  LXD_DIR="${LXD_ONE_DIR}" lxc query /1.0/metrics | grep -F 'lxd_cpu_split_instances{'
  LXD_DIR="${LXD_ONE_DIR}" lxc query /1.0/metrics | grep -F 'lxd_cpu_shared_load{'

  sub_test "Clean up"
  LXD_DIR="${LXD_ONE_DIR}" lxc image delete testimage
  _clustering_capabilities_teardown
}

# _clustering_capabilities_teardown stops the two members of the clustering_capabilities suite and removes their network.
_clustering_capabilities_teardown() {
  LXD_DIR="${LXD_TWO_DIR}" lxd shutdown
  LXD_DIR="${LXD_ONE_DIR}" lxd shutdown

  rm -f "${LXD_TWO_DIR}/unix.socket"
  rm -f "${LXD_ONE_DIR}/unix.socket"

  teardown_clustering_netns
  teardown_clustering_bridge

  kill_lxd "${LXD_ONE_DIR}"
  kill_lxd "${LXD_TWO_DIR}"
}

# _clustering_capabilities_assert_held succeeds when the instances hold count dedicated CPUs on member, or on all
# members when member is empty.
_clustering_capabilities_assert_held() {
  local member="${1}"
  local count="${2}"

  LXD_DIR="${LXD_ONE_DIR}" lxc query /1.0/cluster/capabilities | jq --exit-status --arg m "${member}" --argjson n "${count}" '[.[] | select($m == "" or .member == $m) | .cpus[] | select(.held)] | length == $n'
}

# _clustering_capabilities_core_cookie prints the core scheduling cookie of the init process of the instance, with
# prctl(PR_SCHED_CORE, PR_SCHED_CORE_GET).
_clustering_capabilities_core_cookie() {
  local pid
  pid="$(LXD_DIR="${LXD_ONE_DIR}" lxc list -f csv -c p "${1}")"
  python3 -c '
import ctypes
import sys

libc = ctypes.CDLL(None, use_errno=True)
cookie = ctypes.c_ulonglong(0)
if libc.prctl(62, 0, int(sys.argv[1]), 0, ctypes.byref(cookie)) != 0:
    sys.exit("prctl: errno %d" % ctypes.get_errno())

print(cookie.value)
' "${pid}"
}
