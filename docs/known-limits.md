# Known limits

- **One PC and one server per window.**
- **The window runs on Windows only**, 10 or 11, x64. Only the collector for the optional server runs on Linux, x64.
- **GPU detail.** The load is read for any GPU, but only NVIDIA and Intel ones have a load chart in the **GPU** view; another
  one, AMD included, is a line in **Overview**. Name, clocks, power, temperature and memory detail need an NVIDIA GPU.
- **No CPU temperature.** Windows offers no reliable reading without a kernel driver.
- **The charts of the Network tab are fixed:** all traffic and Tailscale, Firefox, everything else. For other programs see
  **Network by program**, on **This computer** > **Overview**, which draws the busiest ones as layers.
- **Network figures per program** come from the kernel's trace and arrive about two seconds late.
- **Past ranges hold the busiest processes only.** **Now** in the Processes view lists every process.
- **A window without a GPU** draws on the CPU. In a virtual machine with no 3D acceleration it used about 30 % of one core on
  the This computer tab, with a range of 60 minutes. On a laptop with a GPU it is a few percent.
- **Tested on** Windows 11 Pro 24H2, on a laptop, and Windows 11 Enterprise LTSC 2024 (build 26100), in a virtual machine
  without a battery or an NVIDIA GPU. Windows 10 is untested. The server collector was tested on Ubuntu.
  Its installer needs systemd and OpenSSH with the `sshd_config.d` folder, and is untested on Fedora, RHEL and Arch.

## Not in this release, but wanted

- Several servers in one window.
- Job names read from Task Scheduler itself.
- A choice of charts on the Network tab.
