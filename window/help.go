package main

import "strings"

// helpTexts: the ⓘ panel texts, by id. The ** pairs mark the terms the user reads first; the
// panel draws plain text, so helpText drops them.
var helpTexts = map[string]string{
	"ram":     "**In use:** memory programs hold right now. **Being written out:** changed pages on their way to disk. **Compressed:** pages Windows squeezed to keep them in RAM. **Cache, reusable:** files kept in case they are read again; Windows hands this over the moment a program needs it, so a large cache is not a warning. **Free:** nothing in it.",
	"commit":  "**Commit** is memory Windows has promised to programs, whether they have touched it or not. **Limit** is RAM plus the page file. When commit reaches the limit, programs fail to get memory even if RAM looks free. **Page file used** is the part held on disk.",
	"waiting": "Windows has no pressure percentage like Linux, so these are counts and milliseconds. **Run queue:** threads ready but with no free core. **Disk queue:** requests waiting on the disk. **Read and write ms:** how long one request takes. **Hard faults:** pages read back from disk because they were not in RAM. A short spike is normal. A rise that lasts means that resource is holding work back.",
	"disk":    "Free space swings have usual causes. A system-managed page file grows and shrinks on its own. Hibernation and swap files are fixed sizes that appear with their features. Restore points grow until their limit. Temp folders grow until something cleans them. Match the swing against **Known files**, then use **Rank** on the range to see who wrote. **Read** and **Written by process** count what programs read and write through ordinary file calls, from the file cache and through pipes too, but not files a program maps into memory. So they can be higher or lower than what the disk did.",
	"temp":    "GPU, SSD and battery temperatures come from their own sensors. **No CPU temperature:** Windows offers no reliable CPU reading without a kernel driver. **CPU throttling** comes from the thermal zone's passive limit and throttle reasons.",
	"psi":     "The share of the last 10 s in which at least one task had to wait for CPU, memory or disk. Near 0 is healthy. A sustained rise names the resource holding work back. **Full** means every task was waiting at once; it exists for memory and disk only.",
	"storage": "Free space on the mounted storage and in the space file. Both are measured on a slow timer, so the line moves in steps.",
}

// helpText is the panel text for id as one line, nil for an unknown id.
func helpText(id string) []string {
	t, ok := helpTexts[id]
	if !ok {
		return nil
	}
	return []string{strings.ReplaceAll(t, "**", "")}
}
