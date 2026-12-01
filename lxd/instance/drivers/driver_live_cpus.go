package drivers

import (
	"net/http"
	"strconv"

	"github.com/canonical/lxd/lxd/cgroup"
	"github.com/canonical/lxd/lxd/instance/drivers/qmp"
	"github.com/canonical/lxd/lxd/instance/instancetype"
	"github.com/canonical/lxd/shared/api"
)

// LiveCPUCount returns the number of vCPUs that the running VM has.
func (d *qemu) LiveCPUCount() (int64, error) {
	monitor, err := qmp.Connect(d.monitorPath(), qemuSerialChardevName, d.getMonitorEventHandler())
	if err != nil {
		return 0, err
	}

	cpus, err := monitor.QueryHotpluggableCPUs()
	if err != nil {
		return 0, err
	}

	var count int64
	for _, cpu := range cpus {
		if cpu.QOMPath != "" {
			count++
		}
	}

	return count, nil
}

// ApplyLiveCPUs gives the running VM the vCPU count of its limits.cpu.
func (d *qemu) ApplyLiveCPUs() error {
	value := d.expandedConfig["limits.cpu"]
	if value == "" {
		value = instancetype.DefaultVMCPULimit()
	}

	limit, err := strconv.Atoi(value)
	if err != nil {
		return api.StatusErrorf(http.StatusBadRequest, "Cannot change CPU pinning when VM is running")
	}

	return d.setCPUs(limit)
}

// ApplyLiveCPUs asks the scheduler to give the running container the CPUs of its config and of its claim.
func (d *lxc) ApplyLiveCPUs() error {
	cgroup.TaskSchedulerTrigger(d.dbType, d.name, "changed")
	return nil
}
