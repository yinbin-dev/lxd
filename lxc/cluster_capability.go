package main

import (
	"sort"
	"strconv"

	"github.com/spf13/cobra"

	cli "github.com/canonical/lxd/shared/cmd"
)

type cmdClusterCapability struct {
	global  *cmdGlobal
	cluster *cmdCluster
}

func (c *cmdClusterCapability) command() *cobra.Command {
	cmd := &cobra.Command{}
	cmd.Use = usage("capability")
	cmd.Short = "Show the capability inventory of cluster members"
	cmd.Long = cli.FormatSection("Description", cmd.Short)

	clusterCapabilityListCmd := cmdClusterCapabilityList{global: c.global, cluster: c.cluster}
	cmd.AddCommand(clusterCapabilityListCmd.command())

	// Workaround for subcommand usage errors. See: https://github.com/spf13/cobra/issues/706
	cmd.Args = cobra.NoArgs
	cmd.Run = func(cmd *cobra.Command, args []string) { _ = cmd.Usage() }
	return cmd
}

type cmdClusterCapabilityList struct {
	global  *cmdGlobal
	cluster *cmdCluster

	flagFormat string
}

func (c *cmdClusterCapabilityList) command() *cobra.Command {
	cmd := &cobra.Command{}
	cmd.Use = usage("list", "[<remote>:]")
	cmd.Aliases = []string{"ls"}
	cmd.Short = "List the GPU, accelerated NIC and CPU pool inventory of each cluster member"
	cmd.Long = cli.FormatSection("Description", cmd.Short)
	cmd.Flags().StringVarP(&c.flagFormat, "format", "f", "table", cli.FormatStringFlagLabel("Format (csv|json|table|yaml|compact)"))

	cmd.RunE = c.run

	cmd.ValidArgsFunction = func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		if len(args) == 0 {
			return c.global.cmpRemotes(toComplete, ":", false, instanceServerRemoteCompletionFilters(*c.global.conf)...)
		}

		return nil, cobra.ShellCompDirectiveNoFileComp
	}

	return cmd
}

func (c *cmdClusterCapabilityList) run(cmd *cobra.Command, args []string) error {
	exit, err := c.global.CheckArgs(cmd, args, 0, 1)
	if exit {
		return err
	}

	remote := ""
	if len(args) == 1 {
		remote = args[0]
	}

	resources, err := c.global.ParseServers(remote)
	if err != nil {
		return err
	}

	capabilities, err := resources[0].server.GetClusterCapabilities()
	if err != nil {
		return err
	}

	// One line for each resource group, and one line for each CPU pool of each NUMA node.
	data := [][]string{}
	for _, member := range capabilities {
		for _, resource := range member.Resources {
			data = append(data, []string{member.Member, resource.Type, resource.GroupKey, strconv.FormatInt(resource.NUMANode, 10),
				strconv.FormatInt(resource.Limit, 10), strconv.FormatInt(resource.Used, 10)})
		}

		type poolKey struct {
			pool     string
			numaNode int64
		}

		total := map[poolKey]int64{}
		held := map[poolKey]int64{}
		for _, cpu := range member.CPUs {
			key := poolKey{pool: cpu.Pool, numaNode: cpu.NUMANode}
			total[key]++
			if cpu.Held {
				held[key]++
			}
		}

		for key, count := range total {
			if key.pool == "cpu_shared" {
				continue // The cpu_shared resource line shows the shared pool with its overcommit.
			}

			data = append(data, []string{member.Member, key.pool, "numa" + strconv.FormatInt(key.numaNode, 10),
				strconv.FormatInt(key.numaNode, 10), strconv.FormatInt(count, 10), strconv.FormatInt(held[key], 10)})
		}
	}

	sort.Sort(cli.SortColumnsNaturally(data))

	header := []string{"MEMBER", "TYPE", "GROUP", "NUMA NODE", "LIMIT", "USED"}

	return cli.RenderTable(c.flagFormat, header, data, capabilities)
}
