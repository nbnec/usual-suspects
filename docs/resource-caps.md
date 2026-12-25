# Resource caps

A monitor must not become a suspect. On Windows `daybook.exe` puts itself in a Job Object at start, and Windows then enforces
the limits:

| Limit | Default | Setting |
|---|---|---|
| CPU while the machine is busy | 15 % of one core | `cpu_floor_pct` |
| CPU while the machine is quiet | 50 % of one core | `cpu_ceiling_pct` |
| Memory | 300 MiB | `mem_limit_mb` |

**How the CPU cap moves.** It starts at the lower figure and stays there for the first 60 seconds. It rises after 3 quiet
seconds in a row: the machine under 70 % busy, at most one thread waiting for a CPU, and the collector's own use over the last
60 seconds under 10 % of one core. It falls back at once when the machine is over 80 % busy, more than two threads wait, or the
collector's own use is over 12 % of one core. Waking from sleep or a change of the clock starts the 60 seconds again. A set
`cpu_rate` replaces all this with one fixed cap.

**Priority.** Within the caps the collector runs at above-normal priority, and its sampling thread at the highest thread
priority of that class. Without this it would miss seconds exactly when the machine is overloaded, which is when you want the
record.

**Memory under pressure.** The collector asks Windows not to take its memory away (`ws_min_mb`), and locks its own memory into
RAM a little at a time, up to a budget (`mem_lock_mb`, 384 MiB). So it does not wait for its own pages while the machine is
short of memory.

**When it falls behind.** If a scan of the processes costs too much, the collector scans less often, every 10 seconds, until it
has recovered. The window says so for the range.

If the Job Object cannot be set up, the collector runs without caps and reports it as an event. `constable.exe` has no cap.

On a server the limits are in the systemd unit: `CPUQuota=10%` (of one core) and `MemoryMax=200M`.

The settings are described in [collector-settings.md](collector-settings.md).
