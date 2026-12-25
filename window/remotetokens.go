// The word table: each command word a server command uses, in plain words, with its manual page.
// Doc URLs were written by hand and each was fetched once (HTTP 200).
package main

type word struct{ Means, Doc string }

var words = map[string]word{
	// Shell and /proc
	"for":           {"Repeats the next command once for each item; here, once per thread of the process.", "https://www.gnu.org/software/bash/manual/html_node/Looping-Constructs.html"},
	"echo":          {"Prints text, or writes a value into the file named after >.", "https://www.gnu.org/software/bash/manual/html_node/Bash-Builtins.html"},
	"cat":           {"Prints a file's contents.", "https://man7.org/linux/man-pages/man1/cat.1.html"},
	"tr":            {"Replaces characters; here the zero bytes between arguments become spaces.", "https://man7.org/linux/man-pages/man1/tr.1.html"},
	"du":            {"Shows how much disk space folders use; -x stays on one file system, so network mounts are skipped.", "https://man7.org/linux/man-pages/man1/du.1.html"},
	"oom_score_adj": {"The process's weight when the kernel must kill something to free memory: higher dies first, -1000 never.", "https://man7.org/linux/man-pages/man5/proc_pid_oom_score_adj.5.html"},
	// Processes
	"ps":     {"Lists processes; -L shows each thread, with its ID (tid) and priority (ni).", "https://man7.org/linux/man-pages/man1/ps.1.html"},
	"kill":   {"Sends a signal to a process: TERM asks it to exit, KILL ends it at once.", "https://man7.org/linux/man-pages/man1/kill.1.html"},
	"renice": {"Sets CPU priority (nice): 0 is normal, higher values yield the CPU to others.", "https://man7.org/linux/man-pages/man1/renice.1.html"},
	"ionice": {"Sets disk priority: class 2 levels 0-7, class 3 only when the disk is idle, class 0 the default.", "https://man7.org/linux/man-pages/man1/ionice.1.html"},
	// systemd
	"systemctl":     {"Controls systemd services: status, start, stop, restart, and runtime settings.", "https://www.freedesktop.org/software/systemd/man/latest/systemctl.html"},
	"journalctl":    {"Reads the system log (journal), or reports and trims its size.", "https://www.freedesktop.org/software/systemd/man/latest/journalctl.html"},
	"systemd-cgls":  {"Shows a service's processes as a tree.", "https://www.freedesktop.org/software/systemd/man/latest/systemd-cgls.html"},
	"systemd-cgtop": {"Shows CPU, memory and disk use per service, like top.", "https://www.freedesktop.org/software/systemd/man/latest/systemd-cgtop.html"},
	"MemoryHigh":    {"A soft memory limit: above it the service is slowed and its memory reclaimed, not killed.", "https://www.freedesktop.org/software/systemd/man/latest/systemd.resource-control.html"},
	// Docker
	"docker ps":            {"Lists containers; --filter id= picks one.", "https://docs.docker.com/reference/cli/docker/container/ls/"},
	"docker restart":       {"Stops and starts a container again.", "https://docs.docker.com/reference/cli/docker/container/restart/"},
	"docker stop":          {"Stops a container: TERM first, KILL after a grace period.", "https://docs.docker.com/reference/cli/docker/container/stop/"},
	"docker start":         {"Starts a stopped container.", "https://docs.docker.com/reference/cli/docker/container/start/"},
	"docker logs":          {"Prints a container's output, optionally for a time range.", "https://docs.docker.com/reference/cli/docker/container/logs/"},
	"docker update":        {"Changes a running container's limits, such as memory, without a restart.", "https://docs.docker.com/reference/cli/docker/container/update/"},
	"docker system df":     {"Shows the disk space used by images, containers, volumes and build cache.", "https://docs.docker.com/reference/cli/docker/system/df/"},
	"docker image prune":   {"Deletes dangling images (untagged and unused); -f skips the question.", "https://docs.docker.com/reference/cli/docker/image/prune/"},
	"docker builder prune": {"Deletes the build cache; -f skips the question.", "https://docs.docker.com/reference/cli/docker/builder/prune/"},
	// Packages
	"apt-get": {"Ubuntu's package tool; clean deletes the downloaded package files it keeps in /var/cache/apt/archives.", "https://manpages.ubuntu.com/manpages/resolute/man8/apt-get.8.html"},
}
