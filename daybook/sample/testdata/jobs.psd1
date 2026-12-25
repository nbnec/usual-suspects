# Synthetic job list for the grouping tests: the shapes daybook's parser reads, with made-up names and paths.
# Each entry is a line holding only "@{" up to a line holding only "}", with one-line 'strings'; Args may span lines.
@{
    Jobs = @(
        # A job run through a wrapper script (the wrapper's own command line carries -Name <Name>).
        @{
            Name        = 'disk-report'
            Exe         = 'C:\Program Files\PowerShell\7\pwsh.exe'
            Args        = @('-NoProfile', '-NonInteractive', '-ExecutionPolicy', 'Bypass', '-File', 'C:\Jobs\reports\disk-report.ps1')
            Triggers    = @(@{ Type = 'Daily'; At = '2026-01-01T06:30' })
            RunAs       = 'User'
            TimeLimit   = 'PT30M'
            OnBattery   = $false   # skipped on battery
            Docs        = @(
                'C:\Jobs\reports\disk-report.ps1'
            )
        }
        # A long-running tray helper with a KillMatch; it is run directly, not through the wrapper.
        @{
            Name        = 'tray-agent'
            Exe         = 'C:\Jobs\agent\.venv\Scripts\pythonw.exe'
            Args        = @('C:\Jobs\agent\agent.py')
            WorkingDir  = 'C:\Jobs\agent'
            Triggers    = @(@{ Type = 'Logon' })
            RunAs       = 'User'
            Wrap        = $false
            TimeLimit   = 'PT0S'
            Restart     = @{ Count = 5; Every = 'PT1M' }
            StartNow    = $true
            KillMatch   = 'pythonw(\.exe)?"?\s+"?[^"]*agent\.py'
        }
        # A queue worker that starts child processes (rclone, conhost); its KillMatch names its script.
        @{
            Name        = 'photo-sync'
            Exe         = 'C:\Windows\System32\conhost.exe'
            Args        = @('--headless', 'C:\Program Files\PowerShell\7\pwsh.exe', '-NoProfile', '-NonInteractive', '-ExecutionPolicy', 'Bypass', '-File', 'C:\Jobs\photo-sync\sync-queue.ps1', '-Service')
            WorkingDir  = 'C:\Jobs\photo-sync'
            Triggers    = @()   # on demand
            RunAs       = 'User'
            Wrap        = $false
            TimeLimit   = 'PT0S'
            KillMatch   = 'sync-queue\.ps1'
        }
        # A Python job found by its script argument (the path has a space in it).
        @{
            Name        = 'backup-nightly'
            Purpose     = 'copies the nightly backup set to the second disk.'
            Exe         = 'C:\Jobs\backup app\.venv\Scripts\python.exe'
            Args        = @('C:\Jobs\backup app\scripts\nightly_copy.py', 'pull')
            WorkingDir  = 'C:\Jobs\backup app'
            Triggers    = @(@{ Type = 'Repeat'; Start = '2026-01-01T00:05'; Every = 'PT30M' })
            RunAs       = 'S4U'
            TimeLimit   = 'PT3H'
        }
        # Args that span several lines, mixing one item per line and a comma list.
        @{
            Name        = 'report-weekly'
            Purpose     = 'builds the weekly report from the exported files; it doesn''t send anything.'
            Exe         = 'C:\Python312\python.exe'
            Args        = @(
                'C:\Jobs\report\build_report.py'
                'C:\Jobs\report\in1'
                'C:\Jobs\report\in2'
                'C:\Jobs\report\in3'
                '--control', 'C:\Jobs\report\fixture'
                '--expect', 'ab12cd00:data.csv'
                '--notice'
            )
            Triggers    = @(@{ Type = 'Weekly'; At = '2026-01-02T12:00'; Days = @('Friday') })
            RunAs       = 'S4U'
            TimeLimit   = 'PT15M'
            Hidden      = $true
        }
    )
    Retired = @(
        @{ Name = 'old-relay'; Reason = 'replaced by backup-nightly' }
    )
}
