// Command air-hole is an on-demand AirPrint / IPP Everywhere printer that
// saves every job as a PDF in the current directory.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	flag "github.com/spf13/pflag"

	"github.com/rarugitu/air-hole/internal/capability"
	"github.com/rarugitu/air-hole/internal/ipp"
	"github.com/rarugitu/air-hole/internal/jobs"
	"github.com/rarugitu/air-hole/internal/mdns"
	"github.com/rarugitu/air-hole/internal/output"
)

// version is set at build time with -ldflags "-X main.version=…".
var version = "dev"

const (
	defaultPort    = 8631
	maxConnections = 16
	shutdownGrace  = 10 * time.Second
)

type options struct {
	output     string
	name       string
	port       int
	portSet    bool
	paper      string
	interfaces []string
	mdns       string
	verbose    bool
	dump       string
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	opts, code, done := parseFlags(args, stdout, stderr)
	if done {
		return code
	}
	console := log.New(stdout, "", 0)
	errlog := log.New(stderr, "air-hole: ", 0)

	out, err := output.Open(opts.output)
	if err != nil {
		errlog.Print(err)
		return 1
	}
	paper := capability.DefaultPaper(nil)
	switch strings.ToLower(opts.paper) {
	case "":
	case "a4":
		paper = capability.A4
	case "letter":
		paper = capability.Letter
	default:
		errlog.Printf("unknown --paper %q (want a4 or letter)", opts.paper)
		return 2
	}

	adv, err := mdns.New(opts.mdns)
	if err != nil {
		errlog.Print(err)
		return 1
	}
	defer adv.Close()
	mdnsHost := adv.Hostname()
	shortHost, _, _ := strings.Cut(mdnsHost, ".")
	if opts.name == "" {
		opts.name = "air-hole @ " + shortHost
	}
	if len(opts.interfaces) > 1 && opts.mdns != "none" {
		errlog.Print("note: with several --interface values the printer is advertised on all interfaces")
	}

	listeners, port, err := listen(opts, errlog)
	if err != nil {
		errlog.Print(err)
		return 1
	}

	mgr := jobs.NewManager()
	srv := ipp.New(ipp.Config{
		Name:    opts.name,
		UUID:    capability.StableUUID(shortHost, opts.name),
		Paper:   paper,
		Version: version,
		Out:     out,
		Jobs:    mgr,
		DumpDir: opts.dump,
		Verbose: opts.verbose,
		Log:     console,
	})
	httpSrv := &http.Server{
		Handler:           srv,
		ReadHeaderTimeout: 30 * time.Second,
		IdleTimeout:       30 * time.Second,
		ErrorLog:          log.New(io.Discard, "", 0),
	}
	for _, l := range listeners {
		go httpSrv.Serve(limitListener(l, maxConnections))
	}

	hostPort := net.JoinHostPort(mdnsHost, strconv.Itoa(port))
	svc := mdns.Service{
		Name: opts.name,
		Port: port,
		TXT: capability.TXT(capability.TXTParams{
			Hostname: shortHost,
			AdminURL: "http://" + hostPort + "/",
			UUID:     capability.StableUUID(shortHost, opts.name),
		}),
	}
	if len(opts.interfaces) == 1 {
		svc.Interface = opts.interfaces[0]
	}
	regCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	registered, err := adv.Register(regCtx, svc)
	cancel()
	if err != nil {
		errlog.Printf("advertising the printer failed: %v", err)
		return 1
	}
	if registered != opts.name {
		srv.SetName(registered)
	}

	printBanner(stdout, banner{
		name:    registered,
		backend: adv.Backend(),
		url:     "ipp://" + hostPort + capability.ResourcePath,
		dir:     out.Path(),
		paper:   paper,
	})
	for _, hint := range startupHints(port) {
		fmt.Fprintln(stderr, hint)
	}

	// First Ctrl+C: withdraw, stop accepting, let a job in flight finish.
	// Second Ctrl+C: exit now and remove partial files (F-C2).
	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	<-sigs
	fmt.Fprintln(stdout)
	adv.Close()
	srv.StopAccepting()
	go func() {
		<-sigs
		out.RemoveActive()
		fmt.Fprintln(stdout, "Stopped immediately; partial files removed.")
		os.Exit(130)
	}()
	if _, processing := mgr.Counts(); processing {
		fmt.Fprintln(stdout, "Withdrawn from network. Finishing the job in progress (Ctrl+C again to abort)…")
	}
	finished := mgr.Shutdown(shutdownGrace)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	httpSrv.Shutdown(ctx)
	cancel()
	if !finished {
		out.RemoveActive()
		fmt.Fprintln(stdout, "A job was still in progress after 10 s; it was discarded.")
	}
	saved := 0
	for _, j := range mgr.List("completed") {
		if j.State == jobs.Completed {
			saved++
		}
	}
	fmt.Fprintf(stdout, "Withdrawn from network. %d %s saved.\n", saved, plural(saved, "job", "jobs"))
	return 0
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func parseFlags(args []string, stdout, stderr io.Writer) (opts options, code int, done bool) {
	fs := flag.NewFlagSet("air-hole", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.SortFlags = false
	fs.StringVarP(&opts.output, "output", "o", ".", "where PDFs are written")
	fs.StringVarP(&opts.name, "name", "n", "", `printer name shown to clients (default "air-hole @ <hostname>")`)
	fs.IntVarP(&opts.port, "port", "p", defaultPort, "IPP/HTTP port (falls back to a free port if busy and not set)")
	fs.StringVar(&opts.paper, "paper", "", "default paper size: a4 or letter (default: from locale)")
	fs.StringArrayVarP(&opts.interfaces, "interface", "i", nil, "bind and advertise only on this interface (repeatable)")
	fs.StringVar(&opts.mdns, "mdns", "auto", "mDNS backend: auto, dns-sd, avahi or none (testing: no advertising)")
	fs.BoolVarP(&opts.verbose, "verbose", "v", false, "log every IPP operation")
	fs.StringVar(&opts.dump, "dump", "", "also save raw IPP requests and documents to `DIR` (troubleshooting)")
	showVersion := fs.Bool("version", false, "print the version and exit")
	help := fs.BoolP("help", "h", false, "show this help")
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "air-hole — AirPrint printer that saves every job as a PDF\n\nUsage:\n  air-hole [flags]\n\nFlags:\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return opts, 0, true
		}
		return opts, 2, true
	}
	if *help {
		fs.SetOutput(stdout)
		fs.Usage()
		return opts, 0, true
	}
	if *showVersion {
		fmt.Fprintln(stdout, "air-hole", versionString())
		return opts, 0, true
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "air-hole: unexpected argument %q\n", fs.Arg(0))
		fs.Usage()
		return opts, 2, true
	}
	if opts.port < 0 || opts.port > 65535 {
		fmt.Fprintf(stderr, "air-hole: invalid --port %d\n", opts.port)
		return opts, 2, true
	}
	opts.portSet = fs.Changed("port")
	return opts, 0, false
}

func versionString() string {
	v := version
	if info, ok := debug.ReadBuildInfo(); ok {
		var rev, when string
		for _, s := range info.Settings {
			switch s.Key {
			case "vcs.revision":
				rev = s.Value
			case "vcs.time":
				when = s.Value
			}
		}
		if len(rev) > 12 {
			rev = rev[:12]
		}
		if rev != "" {
			v += " (" + rev
			if when != "" {
				v += ", " + when
			}
			v += ")"
		}
	}
	return v
}

// listen opens the IPP listeners. Without an explicit --port, a busy 8631
// falls back to a free port (F-I1).
func listen(opts options, errlog *log.Logger) ([]net.Listener, int, error) {
	addrs := []string{""}
	if len(opts.interfaces) > 0 {
		addrs = nil
		for _, name := range opts.interfaces {
			ifi, err := net.InterfaceByName(name)
			if err != nil {
				return nil, 0, fmt.Errorf("--interface %s: %w", name, err)
			}
			ifAddrs, err := ifi.Addrs()
			if err != nil {
				return nil, 0, fmt.Errorf("--interface %s: %w", name, err)
			}
			for _, a := range ifAddrs {
				ipn, ok := a.(*net.IPNet)
				if !ok {
					continue
				}
				host := ipn.IP.String()
				if ipn.IP.To4() == nil {
					if ipn.IP.IsLinkLocalUnicast() {
						host += "%" + name
					}
				}
				addrs = append(addrs, host)
			}
		}
		if len(addrs) == 0 {
			return nil, 0, errors.New("the selected interfaces have no IP addresses")
		}
	}
	port := opts.port
	var ls []net.Listener
	for i, a := range addrs {
		l, err := net.Listen("tcp", net.JoinHostPort(a, strconv.Itoa(port)))
		if err != nil && i == 0 && !opts.portSet && errors.Is(err, syscall.EADDRINUSE) {
			errlog.Printf("port %d is busy; using a free port instead", port)
			l, err = net.Listen("tcp", net.JoinHostPort(a, "0"))
		}
		if err != nil {
			for _, l := range ls {
				l.Close()
			}
			return nil, 0, fmt.Errorf("listen on port %d: %w", port, err)
		}
		if i == 0 {
			port = l.Addr().(*net.TCPAddr).Port
		}
		ls = append(ls, l)
	}
	return ls, port, nil
}

// limitListener caps concurrent connections (PRD §9).
func limitListener(l net.Listener, n int) net.Listener {
	return &limited{Listener: l, sem: make(chan struct{}, n)}
}

type limited struct {
	net.Listener
	sem chan struct{}
}

func (l *limited) Accept() (net.Conn, error) {
	l.sem <- struct{}{}
	c, err := l.Listener.Accept()
	if err != nil {
		<-l.sem
		return nil, err
	}
	return &limitedConn{Conn: c, release: func() { <-l.sem }}, nil
}

type limitedConn struct {
	net.Conn
	once    sync.Once
	release func()
}

func (c *limitedConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.release)
	return err
}

type banner struct {
	name, backend, url, dir, paper string
}

func printBanner(w io.Writer, b banner) {
	fmt.Fprintf(w, "air-hole %s · AirPrint → PDF\n", version)
	fmt.Fprintf(w, "  printer  %-30s advertised via %s\n", strconv.Quote(b.name), b.backend)
	fmt.Fprintf(w, "  url      %s\n", b.url)
	fmt.Fprintf(w, "  saving   %s\n", b.dir)
	fmt.Fprintf(w, "  paper    %s\n", b.paper)
	fmt.Fprintf(w, "  accepts  PDF (Apple raster, PWG raster and JPEG are coming in a later version)\n")
	fmt.Fprintf(w, "Ready. Print from any iPhone, iPad, Mac or Android device on this network. Ctrl+C to stop.\n\n")
}

// startupHints warns about things that commonly keep clients from seeing
// the printer (F-C5).
func startupHints(port int) []string {
	var hints []string
	if !hasUsableInterface() {
		hints = append(hints, "warning: no network interface with multicast is up; other devices can't discover the printer")
	}
	if data, err := os.ReadFile("/etc/ufw/ufw.conf"); err == nil && strings.Contains(string(data), "ENABLED=yes") {
		hints = append(hints, fmt.Sprintf("hint: ufw is active; allow mDNS and IPP with: sudo ufw allow 5353/udp && sudo ufw allow %d/tcp", port))
	}
	if _, err := os.Stat("/run/firewalld"); err == nil {
		hints = append(hints, fmt.Sprintf("hint: firewalld is running; allow mDNS and IPP with: sudo firewall-cmd --add-service=mdns --add-port=%d/tcp", port))
	}
	return hints
}

func hasUsableInterface() bool {
	ifs, err := net.Interfaces()
	if err != nil {
		return true
	}
	for _, ifi := range ifs {
		if ifi.Flags&net.FlagUp == 0 || ifi.Flags&net.FlagLoopback != 0 || ifi.Flags&net.FlagMulticast == 0 {
			continue
		}
		if addrs, _ := ifi.Addrs(); len(addrs) > 0 {
			return true
		}
	}
	return false
}
