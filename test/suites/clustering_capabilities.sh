test_clustering_capabilities() {
  # The daemons of this suite and the client run with the capability_placement feature preview.
  local LXD_FEATURES="${LXD_FEATURES:-}"
  enable_feature_preview capability_placement

  spawn_lxd_and_bootstrap_cluster

  local cert
  cert="$(cert_to_yaml "${LXD_ONE_DIR}/cluster.crt")"

  spawn_lxd_and_join_cluster "${cert}" 2 1 "${LXD_ONE_DIR}"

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
  local err_msg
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
