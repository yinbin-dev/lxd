package main

/*
#include "config.h"

#include <fcntl.h>
#include <libgen.h>
#include <sched.h>
#include <stdbool.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/prctl.h>
#include <sys/types.h>
#include <unistd.h>

#include "lxd.h"
#include "memory_utils.h"
#include "mount_utils.h"
#include "syscall_numbers.h"
#include "syscall_wrappers.h"

void forkcoresched(void)
{
	char *cur = NULL;
	pid_t source = 0;
	int ret;
	__u64 cookie;

	// Check that we're root
	if (geteuid() != 0)
		_exit(EXIT_FAILURE);

	// Get the subcommand
	cur = advance_arg(false);
	if (cur == NULL ||
	    (strcmp(cur, "--help") == 0 ||
	     strcmp(cur, "--version") == 0 || strcmp(cur, "-h") == 0))
		_exit(EXIT_SUCCESS);

	// Take the cookie of the source thread. Create a new cookie when the source has none.
	if (strncmp(cur, "--share-from=", 13) == 0) {
		source = atoi(cur + 13);
		cur = advance_arg(false);
		if (cur == NULL)
			_exit(EXIT_FAILURE);
	}

	if (source <= 0 || core_scheduling_cookie_share_with(source) ||
	    !core_scheduling_cookie_valid(core_scheduling_cookie_get(0))) {
		ret = core_scheduling_cookie_create_thread(0);
		if (ret)
			_exit(EXIT_FAILURE);
	}

	cookie = core_scheduling_cookie_get(0);
	if (!core_scheduling_cookie_valid(cookie))
		_exit(EXIT_FAILURE);

	for (const char *pidstr = cur; pidstr; pidstr = advance_arg(false)) {
		ret = core_scheduling_cookie_share_to(atoi(pidstr));
		if (ret)
			_exit(EXIT_FAILURE);

		cookie = core_scheduling_cookie_get(0);
		if (!core_scheduling_cookie_valid(cookie))
			_exit(EXIT_FAILURE);
	}

	_exit(EXIT_SUCCESS);
}
*/
import "C"

import (
	"errors"

	"github.com/spf13/cobra"

	// Used by cgo.
	_ "github.com/canonical/lxd/lxd/include"
)

type cmdForkcoresched struct {
	global *cmdGlobal
}

func (c *cmdForkcoresched) command() *cobra.Command {
	// Main subcommand
	cmd := &cobra.Command{}
	cmd.Use = "forkcoresched [--share-from=<PID>] <PID> [...]"
	cmd.Short = "Move processes into a core scheduling domain"
	cmd.Long = `Description:
  Move processes into a core scheduling domain

  This command is used to move a set of processes into a new core scheduling
  domain, or into the domain of the --share-from process when it has one.
`
	cmd.RunE = c.run
	cmd.Hidden = true

	return cmd
}

func (c *cmdForkcoresched) run(cmd *cobra.Command, args []string) error {
	return errors.New("This command should have been intercepted in cgo")
}
