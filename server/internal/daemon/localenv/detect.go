package localenv

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Listener is a process listening on a TCP port.
type Listener struct {
	PID     int
	Port    int
	Command string
	Cwd     string
	address netip.AddrPort
	socket  string
	started int64 // process generation, where socket IDs can be reused
}

// Detector finds servers running inside task directories that nobody
// declared, so a repository with no environments file still shows what its
// agent started.
type Detector struct {
	// PublicHost is the host in a server's URL, as ParsePublicHost returns it.
	PublicHost string

	// ignore holds command names that are never an environment: the agent
	// CLIs themselves and the multica binary.
	ignore  map[string]bool
	list    func(ctx context.Context) ([]Listener, error)
	inspect func(ctx context.Context, pids []int) map[int]Process
	isCDP   func(ctx context.Context, port int) bool
	now     func() time.Time
	// webScheme is "http" or "https" for a port that answers as a web server.
	webScheme func(ctx context.Context, port int) string

	mu   sync.Mutex
	seen map[string]*sighting
	// procs and cdp remember what a process is and which of its ports speak
	// DevTools, so a settled answer is looked up once rather than every scan.
	// An answer that can still change -- a process not yet showing as an app,
	// a port not yet answering as DevTools -- is asked again, per the recheck
	// kept for it.
	procs       map[int]Process
	cdp         map[[2]int]bool
	procChecks  map[int]*recheck
	probeChecks map[[2]int]*recheck
	owned       map[Owned][]Listener
	web         map[[2]int]string
	webChecks   map[[2]int]*recheck
}

// Owned is a port an environment's own processes listen on.
type Owned struct {
	Key  string
	Port int
}

// recheck paces repeated lookups of an answer that may still change: every
// scan for the first few, when a starting app settles, then every tenth, so a
// process that never becomes an app costs next to nothing.
type recheck struct{ tries, wait int }

func (r *recheck) due() bool {
	if r.wait > 0 {
		r.wait--
		return false
	}
	r.tries++
	if r.tries > 5 {
		r.wait = 9
	}
	return true
}

type sighting struct {
	first time.Time
	scans int
}

func NewDetector(ignoreCommands []string) *Detector {
	ignore := map[string]bool{"multica": true}
	for _, c := range ignoreCommands {
		if c = strings.ToLower(strings.TrimSpace(c)); c != "" {
			ignore[c] = true
		}
	}
	return &Detector{
		PublicHost: DefaultHost,
		ignore:     ignore, list: listListeners, inspect: inspectProcesses, isCDP: probeCDP, webScheme: probeWeb, now: time.Now,
		seen: make(map[string]*sighting), procs: make(map[int]Process), cdp: make(map[[2]int]bool),
		procChecks: make(map[int]*recheck), probeChecks: make(map[[2]int]*recheck),
		web: make(map[[2]int]string), webChecks: make(map[[2]int]*recheck),
	}
}

// Detect lists the servers whose working directory belongs to a task.
// resolve maps a working directory to its task; owner names the declared
// environment a process belongs to, if any. A server is reported from its
// second sighting on, so test servers that live for a moment never show up.
//
// A desktop app is reported once, as an app with no URL, however many ports
// it listens on. A DevTools port is never reported as a URL: opening it shows
// a debugger page, not the app.
//
// The servers of a declared environment are already listed under it and are
// left out. A desktop app among them is returned under the environment's own
// key, with the config source, so the caller can show that environment as the
// app and bring its window forward.
func (d *Detector) Detect(ctx context.Context, resolve func(cwd string) (Task, bool), owner func(pid int) string) ([]Environment, error) {
	listeners, err := d.list(ctx)
	if err != nil {
		return nil, err
	}
	type candidate struct {
		Listener
		task  Task
		owner string
	}
	// Probes dial localhost by port, so a non-web listener can be reached
	// through another candidate with the same port on a different address.
	noProbePorts := make(map[int]bool)
	var candidates []candidate
	pids := make([]int, 0, len(listeners))
	deviceListeners := make(map[int][]Listener)
	for _, l := range listeners {
		command := strings.ToLower(l.Command)
		if command == "apksim" || command == "java" || strings.HasPrefix(command, "qemu-system-") {
			deviceListeners[l.PID] = append(deviceListeners[l.PID], l)
		}
		if command == "apksim" || command == "adb" || command == "netsimd" || strings.HasPrefix(command, "emulator") || strings.HasPrefix(command, "qemu") {
			noProbePorts[l.Port] = true
		}
		if command == "java" {
			pids = append(pids, l.PID)
		}
		if l.Cwd == "" || command == "netsimd" || d.ignore[command] {
			continue
		}
		task, ok := resolve(l.Cwd)
		if !ok {
			continue
		}
		candidates = append(candidates, candidate{l, task, owner(l.PID)})
	}
	for _, c := range candidates {
		pids = append(pids, c.PID)
	}
	procs := d.processes(ctx, pids)
	for _, l := range listeners {
		if isAPKSIM(l.Command, procs[l.PID].Args) {
			noProbePorts[l.Port] = true
		}
	}
	var servers [][2]int
	for _, c := range candidates {
		if c.owner == "" && !noProbePorts[c.Port] && !procs[c.PID].debugs(c.Port) {
			servers = append(servers, [2]int{c.PID, c.Port})
		}
	}
	web := d.webSchemes(ctx, servers)

	now := d.now()
	found := make(map[string]Environment)
	debugPorts := make(map[string][]int)
	owned := make(map[Owned][]Listener)
	for _, c := range candidates {
		proc := procs[c.PID]
		if c.owner != "" {
			if !proc.debugs(c.Port) {
				key := Owned{c.owner, c.Port}
				owned[key] = append(owned[key], c.Listener)
			}
			if _, dup := found[c.owner]; proc.App != "" && !dup {
				found[c.owner] = Environment{
					Key: c.owner, TaskID: c.task.TaskID, IssueID: c.task.IssueID, Source: SourceConfig, Kind: KindApp,
					Name: truncateName(proc.App), State: StateRunning, Dir: c.task.RootDir,
					pid: c.PID, bundle: proc.Bundle,
				}
			}
			continue
		}
		name := androidEmulatorName(c.Command, proc.Args)
		if isAPKSIM(c.Command, proc.Args) {
			name = "apksim"
		}
		if name != "" {
			id := fmt.Sprintf("android:%d:%d", c.PID, c.started)
			key := detectedAppKey(c.task.RootDir, Process{App: id})
			if prev, ok := found[key]; !ok || c.Port < prev.Port {
				kind, serial := KindServer, ""
				if name != "apksim" && androidATD(name) {
					kind = KindAndroidATD
				} else if c.started != 0 {
					serial = screenSerial(deviceListeners[c.PID], proc)
					if serial != "" {
						kind = KindAndroidScreen
					}
				}
				found[key] = Environment{
					screen: screenSource{serial: serial, started: c.started},
					Key:    key, TaskID: c.task.TaskID, IssueID: c.task.IssueID, Source: SourceDetected,
					Kind: kind, Name: truncateName(name), Port: c.Port, State: StateRunning,
					Dir: c.task.RootDir, pid: c.PID,
				}
			}
			continue
		}
		// A process that may yet be an app is probed like one, so its debug
		// port is not offered as a link while it starts.
		debug := proc.debugs(c.Port) || web[[2]int{c.PID, c.Port}] == webDevTools ||
			(!noProbePorts[c.Port] && (proc.App != "" || proc.Unsettled) && d.speaksCDP(ctx, c.PID, c.Port))
		if proc.App != "" {
			key := detectedAppKey(c.task.RootDir, proc)
			if _, dup := found[key]; !dup {
				found[key] = Environment{
					Key: key, TaskID: c.task.TaskID, IssueID: c.task.IssueID, Source: SourceDetected, Kind: KindApp,
					Name: truncateName(proc.App), State: StateRunning, Dir: c.task.RootDir,
					pid: c.PID, bundle: proc.Bundle,
				}
			}
			if debug {
				debugPorts[key] = append(debugPorts[key], c.Port)
			}
		}
		if debug {
			continue
		}
		key := detectedKey(c.task.RootDir, c.Port)
		owned[Owned{key, c.Port}] = append(owned[Owned{key, c.Port}], c.Listener)
		if _, dup := found[key]; dup {
			continue
		}
		// Only a web server gets a URL, which is also what gets it bridged.
		url := ""
		if scheme := web[[2]int{c.PID, c.Port}]; scheme != "" {
			url = fmt.Sprintf("%s://%s:%d", scheme, d.PublicHost, c.Port)
		}
		found[key] = Environment{
			Key: key, TaskID: c.task.TaskID, IssueID: c.task.IssueID, Source: SourceDetected, Kind: KindServer,
			Name: truncateName(c.Command), URL: url, Port: c.Port, State: StateRunning,
			Dir: c.task.RootDir, pid: c.PID,
		}
	}
	for key, ports := range debugPorts {
		sort.Ints(ports)
		hosts := make([]string, len(ports))
		for i, port := range ports {
			hosts[i] = fmt.Sprintf("localhost:%d", port)
		}
		env := found[key]
		env.Detail = "Remote debugging on " + strings.Join(hosts, ", ")
		found[key] = env
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	d.owned = owned
	out := make([]Environment, 0, len(found))
	for key, env := range found {
		s := d.seen[key]
		if s == nil {
			s = &sighting{first: now}
			d.seen[key] = s
		}
		s.scans++
		if s.scans >= 2 {
			env.StartedAt = s.first
			out = append(out, env)
		}
	}
	for key := range d.seen {
		if _, ok := found[key]; !ok {
			delete(d.seen, key)
		}
	}
	sortEnvironments(out)
	return out, nil
}

// OwnedPorts returns the ports environments listened on at the last scan; scans replace the map.
func (d *Detector) OwnedPorts() map[Owned][]Listener {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.owned
}

// processes returns what each pid is, asking about pids not seen in an
// earlier scan and those whose answer may still change, and forgets pids that
// stopped listening.
func (d *Detector) processes(ctx context.Context, pids []int) map[int]Process {
	d.mu.Lock()
	var ask []int
	live := make(map[int]bool, len(pids))
	for _, pid := range pids {
		if live[pid] {
			continue
		}
		live[pid] = true
		known, ok := d.procs[pid]
		if !ok {
			ask = append(ask, pid)
		} else if known.Unsettled {
			check := d.procChecks[pid]
			if check == nil {
				check = &recheck{tries: 1}
				d.procChecks[pid] = check
			}
			if check.due() {
				ask = append(ask, pid)
			}
		}
	}
	d.mu.Unlock()
	var learned map[int]Process
	if len(ask) > 0 {
		learned = d.inspect(ctx, ask)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for pid, p := range learned {
		d.procs[pid] = p
		if !p.Unsettled {
			delete(d.procChecks, pid)
		}
	}
	for pid := range d.procs {
		if !live[pid] {
			delete(d.procs, pid)
			delete(d.procChecks, pid)
		}
	}
	for k := range d.cdp {
		if !live[k[0]] {
			delete(d.cdp, k)
		}
	}
	for k := range d.probeChecks {
		if !live[k[0]] {
			delete(d.probeChecks, k)
		}
	}
	out := make(map[int]Process, len(pids))
	for _, pid := range pids {
		out[pid] = d.procs[pid]
	}
	return out
}

// speaksCDP remembers a port that answered as DevTools. One that did not may
// simply not be serving yet, so it is probed again rather than written off.
func (d *Detector) speaksCDP(ctx context.Context, pid, port int) bool {
	k := [2]int{pid, port}
	d.mu.Lock()
	if d.cdp[k] {
		d.mu.Unlock()
		return true
	}
	check := d.probeChecks[k]
	if check == nil {
		check = &recheck{}
		d.probeChecks[k] = check
	}
	due := check.due()
	d.mu.Unlock()
	if !due || !d.isCDP(ctx, port) {
		return false
	}
	d.mu.Lock()
	d.cdp[k] = true
	delete(d.probeChecks, k)
	d.mu.Unlock()
	return true
}

// Android's QEMU listens on separate console, ADB and gRPC ports.
func androidEmulatorName(command, args string) string {
	if !strings.HasPrefix(strings.ToLower(command), "qemu-system-") {
		return ""
	}
	fields := strings.Fields(args)
	for i := 1; i < len(fields); i++ {
		if fields[i] == "-avd" && i+1 < len(fields) {
			return fields[i+1]
		}
		if name, ok := strings.CutPrefix(fields[i], "@"); ok && name != "" {
			return name
		}
	}
	// Generic QEMU VMs should continue to appear as ordinary environments.
	if executable, _, _ := strings.Cut(args, " "); strings.Contains(executable, "/emulator/qemu/") {
		return "Android emulator"
	}
	return ""
}

func truncateName(name string) string {
	if r := []rune(name); len(r) > 64 {
		return string(r[:64])
	}
	return name
}

// Stop ends a detected server and waits for its port to be released. It
// signals the listening process only, never its process group: a server an
// agent started in the background shares the agent's group.
func (d *Detector) Stop(ctx context.Context, env Environment) error {
	if !supported {
		return ErrUnsupported
	}
	if env.Source != SourceDetected || env.pid <= 0 || env.pid == os.Getpid() {
		return ErrUnknown
	}
	listening := func() bool {
		listeners, err := d.list(ctx)
		if err != nil {
			return true
		}
		for _, l := range listeners {
			if l.PID == env.pid && l.Port == env.Port {
				return true
			}
		}
		return false
	}
	// The process may have exited, and its pid been reused, since detection.
	if !listening() {
		return nil
	}
	for _, step := range []struct {
		sig  syscall.Signal
		wait time.Duration
	}{{syscall.SIGTERM, stopGrace}, {syscall.SIGKILL, 2 * time.Second}} {
		if err := signalProcess(env.pid, step.sig); err != nil {
			if errors.Is(err, syscall.ESRCH) {
				return nil
			}
			return fmt.Errorf("stop %s: %w", env.Name, err)
		}
		deadline := time.Now().Add(step.wait)
		for time.Now().Before(deadline) {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(500 * time.Millisecond):
			}
			if !listening() {
				return nil
			}
		}
	}
	return fmt.Errorf("%s is still listening on port %d", env.Name, env.Port)
}

// detectedKey is stable across restarts of the same server, and carries no
// local path to the server.
func detectedKey(root string, port int) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%d", root, port)))
	return "detected:" + hex.EncodeToString(sum[:8])
}

// detectedAppKey is stable across restarts of the same app, whatever ports
// it listens on this time.
func detectedAppKey(root string, p Process) string {
	id := p.Bundle
	if id == "" {
		id = p.App
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s\x00app\x00%s", root, id)))
	return "detected:" + hex.EncodeToString(sum[:8])
}

// parsePsArgs reads `ps -o pid=,args=` output into pid → process.
func parsePsArgs(out string) map[int]Process {
	procs := make(map[int]Process)
	scanner := bufio.NewScanner(strings.NewReader(out))
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for scanner.Scan() {
		pidField, args, _ := strings.Cut(strings.TrimSpace(scanner.Text()), " ")
		pid, err := strconv.Atoi(pidField)
		if err != nil || pid <= 0 {
			continue
		}
		procs[pid] = Process{Args: strings.TrimSpace(args)}
	}
	return procs
}

// scanLsofSockets reads the PID, command, device identifier and endpoint fields.
func scanLsofSockets(out string, visit func(pid int, command, socket, endpoint string)) {
	pid, command, socket := 0, "", ""
	scanner := bufio.NewScanner(strings.NewReader(out))
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			continue
		}
		switch line[0] {
		case 'p':
			pid, _ = strconv.Atoi(line[1:])
			command, socket = "", ""
		case 'c':
			command = line[1:]
		case 'f':
			socket = ""
		case 'd':
			if id, err := strconv.ParseUint(line[1:], 0, 64); err == nil && id != 0 {
				socket = line[1:]
			}
		case 'n':
			visit(pid, command, socket, line[1:])
		}
	}
}

func parseLsofListeners(out string) []Listener {
	var listeners []Listener
	scanLsofSockets(out, func(pid int, command, socket, endpoint string) {
		if port := portFromAddress(endpoint); pid > 0 && port > 0 {
			address, _ := netip.ParseAddrPort(endpoint)
			listeners = append(listeners, Listener{PID: pid, Port: port, Command: command, address: address, socket: socket})
		}
	})
	return listeners
}

// parseLsofCwd reads `lsof -a -d cwd -Fpn -p ...` output into pid → cwd.
func parseLsofCwd(out string) map[int]string {
	cwds := make(map[int]string)
	pid := 0
	scanner := bufio.NewScanner(strings.NewReader(out))
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			continue
		}
		switch line[0] {
		case 'p':
			pid, _ = strconv.Atoi(line[1:])
		case 'n':
			if pid > 0 {
				cwds[pid] = line[1:]
			}
		}
	}
	return cwds
}

func portFromAddress(addr string) int {
	addr = strings.TrimSpace(addr)
	if i := strings.Index(addr, "->"); i >= 0 {
		addr = addr[:i]
	}
	i := strings.LastIndex(addr, ":")
	if i < 0 {
		return 0
	}
	port, err := strconv.Atoi(addr[i+1:])
	if err != nil || port <= 0 || port > 65535 {
		return 0
	}
	return port
}

func parseProcNetTCP(out string, into map[string]netip.AddrPort) {
	scanProcTCP(out, func(fields []string) {
		if fields[3] == "0A" {
			if addr := procAddress(fields[1]); addr.IsValid() {
				into[fields[9]] = addr
			}
		}
	})
}

func scanProcTCP(out string, visit func([]string)) {
	scanner := bufio.NewScanner(strings.NewReader(out))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) >= 10 && fields[9] != "0" {
			visit(fields)
		}
	}
}

func procAddress(raw string) netip.AddrPort {
	host, port, _ := strings.Cut(raw, ":")
	ip, err := hex.DecodeString(host)
	n, portErr := strconv.ParseUint(port, 16, 16)
	if err != nil || portErr != nil || n == 0 || (len(ip) != 4 && len(ip) != 16) {
		return netip.AddrPort{}
	}
	for i := 0; i < len(ip); i += 4 {
		binary.BigEndian.PutUint32(ip[i:], binary.NativeEndian.Uint32(ip[i:]))
	}
	addr, _ := netip.AddrFromSlice(ip)
	return netip.AddrPortFrom(addr.Unmap(), uint16(n))
}
