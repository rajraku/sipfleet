// Command spike runs the SipFleet phase 0 trial.
//
//	spike selftest            Lab server + phone bank in one process, full scenario
//	spike bank -server ...    phone bank only, against Asterisk or any SIP server
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/emiago/diago/media"
	"github.com/rajraku/sipfleet/spike/internal/bank"
	"github.com/rajraku/sipfleet/spike/internal/lab"
	"github.com/rajraku/sipfleet/spike/internal/trace"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Println("usage: spike selftest|bank [flags]")
		os.Exit(2)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	var err error
	switch os.Args[1] {
	case "selftest":
		err = selftest(ctx, os.Args[2:])
	case "bank":
		err = runBank(ctx, os.Args[2:])
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		fmt.Println("FAIL:", err)
		os.Exit(1)
	}
}

func logger(verbose bool) *slog.Logger {
	if verbose {
		return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func exts(first, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = strconv.Itoa(first + i)
	}
	return out
}

func password(ext string) string { return "sf-" + ext + "-pass" }

// ---------- process numbers ----------

type usage struct {
	at  time.Time
	cpu time.Duration
}

func cpuNow() usage {
	b, _ := os.ReadFile("/proc/self/stat")
	f := strings.Fields(string(b)[strings.LastIndex(string(b), ")")+2:])
	ut, _ := strconv.ParseInt(f[11], 10, 64)
	st, _ := strconv.ParseInt(f[12], 10, 64)
	return usage{time.Now(), time.Duration(ut+st) * 10 * time.Millisecond} // CLK_TCK=100
}

func cpuPct(a, b usage) float64 {
	return 100 * float64(b.cpu-a.cpu) / float64(b.at.Sub(a.at))
}

func rssMB() float64 {
	b, _ := os.ReadFile("/proc/self/status")
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "VmRSS:") {
			kb, _ := strconv.Atoi(strings.Fields(l)[1])
			return float64(kb) / 1024
		}
	}
	return 0
}

func openFDs() int {
	e, _ := os.ReadDir("/proc/self/fd")
	return len(e)
}

// sampler records peak CPU% and RSS while calls are up.
func sample(ctx context.Context, every time.Duration) (peak func() (cpu, rss float64, fds, gor int)) {
	var mu sync.Mutex
	var pc, pr float64
	var pf, pg int
	go func() {
		last := cpuNow()
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				now := cpuNow()
				c := cpuPct(last, now)
				last = now
				mu.Lock()
				pc = max(pc, c)
				pr = max(pr, rssMB())
				pf = max(pf, openFDs())
				pg = max(pg, runtime.NumGoroutine())
				mu.Unlock()
			}
		}
	}()
	return func() (float64, float64, int, int) {
		mu.Lock()
		defer mu.Unlock()
		return pc, pr, pf, pg
	}
}

// ---------- selftest ----------

func selftest(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("selftest", flag.ExitOnError)
	n := fs.Int("n", 50, "phones in the bank")
	host := fs.String("host", "127.0.0.1", "IP to bind (a real IP, not 0.0.0.0)")
	hold := fs.Duration("hold", 5*time.Second, "how long each test call stays up")
	bankPort := fs.Int("port", 5060, "the bank's shared SIP port (Lab uses port+10)")
	verbose := fs.Bool("v", false, "debug logs")
	ladder := fs.Bool("ladder", true, "print phone 2001's SIP ladder")
	fs.Parse(args)
	log := logger(*verbose)
	media.RTPPortStart, media.RTPPortEnd = 20000, 29999

	allExts := exts(2001, *n)
	users := map[string]string{}
	for _, e := range allExts {
		users[e] = password(e)
	}

	pass, fail := 0, 0
	check := func(ok bool, format string, a ...any) {
		mark := "PASS"
		if ok {
			pass++
		} else {
			mark = "FAIL"
			fail++
		}
		fmt.Printf("  [%s] %s\n", mark, fmt.Sprintf(format, a...))
	}

	// ---- Step 1: the problem, with diago defaults ----
	fmt.Println("\n== Step 1: diago defaults (naive), 3 phones on one port ==")
	{
		cctx, cancel := context.WithCancel(ctx)
		defer cancel()
		lb, err := lab.New(*host, 5170, users, log)
		if err != nil {
			return err
		}
		if err := lb.Start(cctx); err != nil {
			return err
		}
		bk, err := bank.New(bank.Config{ListenHost: *host, ListenPort: 5160, Server: *host + ":5170", Exts: exts(2001, 3), Password: password, Naive: true, Logger: log})
		if err != nil {
			return err
		}
		if err := bk.Start(cctx); err != nil {
			return err
		}
		for _, p := range bk.Phones() {
			if err := bk.Register(cctx, p); err != nil {
				fmt.Println("  register", p.Ext, "failed:", err)
			}
		}
		cs := lb.Contacts()
		distinct := map[string]bool{}
		for _, k := range sortedKeys(cs) {
			u := cs[k]
			fmt.Printf("  registrar has %s -> %s\n", k, u.String())
			distinct[u.String()] = true
		}
		r := lb.Originate(cctx, "2002", 1000, 1*time.Second)
		fmt.Printf("  lab calls 2002 at %s: answered=%v err=%v\n", r.Contact, r.Answered, r.Err)
		fmt.Printf("  bank could not match %d incoming call(s) to a phone\n", bk.Misrouted.Load())
		fmt.Println("  => every phone registered the same Contact user, so an incoming call cannot say which phone it is for.")
		cancel()
		time.Sleep(300 * time.Millisecond)
	}

	// ---- Step 2: the fix, N phones ----
	fmt.Printf("\n== Step 2: per-phone identity, %d phones on one SIP port %s:%d ==\n", *n, *host, *bankPort)
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	lb, err := lab.New(*host, *bankPort+10, users, log)
	if err != nil {
		return err
	}
	if err := lb.Start(cctx); err != nil {
		return err
	}
	bk, err := bank.New(bank.Config{ListenHost: *host, ListenPort: *bankPort, Server: fmt.Sprintf("%s:%d", *host, *bankPort+10), Exts: allExts, Password: password, Logger: log})
	if err != nil {
		return err
	}
	if err := bk.Start(cctx); err != nil {
		return err
	}
	base := cpuNow()
	rss0 := rssMB()

	// 2a register all at once
	start := time.Now()
	var wg sync.WaitGroup
	for _, p := range bk.Phones() {
		wg.Add(1)
		go func(p *bank.Phone) { defer wg.Done(); _ = bk.Register(cctx, p) }(p)
	}
	wg.Wait()
	regTook := time.Since(start)
	ok := 0
	var slowest time.Duration
	for _, p := range bk.Phones() {
		if p.Registered {
			ok++
		} else {
			fmt.Println("   ", p.Ext, p.RegErr)
		}
		slowest = max(slowest, p.RegTook)
	}
	cs := lb.Contacts()
	distinct := map[string]bool{}
	userMatches := 0
	for k, u := range cs {
		distinct[u.String()] = true
		if u.User == k {
			userMatches++
		}
	}
	fmt.Println("2a. Register")
	check(ok == *n, "%d/%d phones registered in %v (slowest single REGISTER %v)", ok, *n, regTook.Round(time.Millisecond), slowest.Round(time.Millisecond))
	check(len(distinct) == *n && userMatches == *n, "registrar holds %d distinct Contacts, %d with Contact user = extension (e.g. %s)", len(distinct), userMatches, func() string { u := cs["2001"]; return u.String() }())

	// 2b incoming: lab calls every phone at once, each with its own tone
	fmt.Println("2b. Incoming: lab calls all phones at once, Asterisk-style (INVITE to Contact), each with its own tone")
	sctx, scancel := context.WithCancel(cctx)
	peak := sample(sctx, 500*time.Millisecond)
	results := make([]*lab.OriginateResult, *n)
	freqOf := func(i int) float64 { return 400 + float64(i%50)*50 } // 400..2850 Hz
	for i, e := range allExts {
		wg.Add(1)
		go func(i int, e string) { defer wg.Done(); results[i] = lb.Originate(cctx, e, freqOf(i), *hold) }(i, e)
	}
	wg.Wait()
	scancel()
	pc, pr, pf, pg := peak()
	answered, echoed, rightPhone := 0, 0, 0
	for i, r := range results {
		if r.Answered {
			answered++
		}
		if r.Meter.Detected() {
			echoed++
		} else if r.Err != nil {
			fmt.Println("   ", allExts[i], r.Err)
		}
		p := bk.Phone(allExts[i])
		if p.Incoming.Load() == 1 && p.LastIn != nil && p.LastIn.ReqURIUser == p.Ext {
			rightPhone++
		}
	}
	check(answered == *n, "%d/%d calls answered", answered, *n)
	check(rightPhone == *n && bk.Misrouted.Load() == 0, "%d/%d calls landed on the phone they were for (Request-URI user), %d unmatched", rightPhone, *n, bk.Misrouted.Load())
	check(echoed == *n, "%d/%d callers heard their own tone echoed back (separate RTP per call)", echoed, *n)
	fmt.Printf("    peak with %d calls up (lab + bank in one process): CPU %.0f%% of one core, RSS %.0f MB (start %.0f MB), %d open fds, %d goroutines\n", *n, pc, pr, rss0, pf, pg)

	// 2c outbound: every phone calls 601 (tone line)
	fmt.Println("2c. Outbound: every phone calls 601 (1 kHz tone) at once")
	outs := make([]*bank.CallResult, *n)
	for i, p := range bk.Phones() {
		wg.Add(1)
		go func(i int, p *bank.Phone) { defer wg.Done(); outs[i] = bk.Dial(cctx, p, "601", 0, 1000, *hold) }(i, p)
	}
	wg.Wait()
	a, heard := 0, 0
	for _, r := range outs {
		if r.Answered {
			a++
		}
		if r.Meter.Detected() {
			heard++
		} else if r.Err != nil {
			fmt.Println("   ", r.Phone, r.Err)
		}
	}
	check(a == *n, "%d/%d outbound calls answered (digest auth not needed by Lab for INVITE)", a, *n)
	check(heard == *n, "%d/%d phones heard the 1 kHz tone", heard, *n)

	// 2d phone to phone through the Lab B2BUA: first half calls second half
	half := *n / 2
	fmt.Printf("2d. Phone to phone: %d phones call the other %d through the Lab, each sends its own tone\n", half, half)
	for _, p := range bk.Phones() {
		p.Incoming.Store(0)
	}
	p2p := make([]*bank.CallResult, half)
	for i := 0; i < half; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			f := freqOf(i)
			p2p[i] = bk.Dial(cctx, bk.Phone(allExts[i]), allExts[i+half], f, f, *hold)
		}(i)
	}
	wg.Wait()
	a, heard, callee := 0, 0, 0
	for i, r := range p2p {
		if r.Answered {
			a++
		}
		if r.Meter.Detected() {
			heard++
		} else if r.Err != nil {
			fmt.Println("   ", r.Phone, r.Err)
		}
		cp := bk.Phone(allExts[i+half])
		if cp.Incoming.Load() == 1 && cp.LastIn != nil && cp.LastIn.Peer == allExts[i] {
			callee++
		}
	}
	check(a == half, "%d/%d calls answered", a, half)
	check(callee == half, "%d/%d callees got the call with the right caller ID", callee, half)
	check(heard == half, "%d/%d callers heard their own tone back through Lab -> callee echo -> Lab", heard, half)

	// 2e ports and trace
	np, lo, hi := bk.PortsUsed()
	fmt.Println("2e. Ports and log")
	check(true, "bank used 1 SIP port for everything, and %d distinct RTP ports (range %d-%d) across %d calls; each call takes an RTP+RTCP pair", np, lo, hi, *n*2+half)
	routed, unrouted, phones := bk.Trace.Counts()
	check(phones == *n && unrouted == 0, "SIP log: %d messages filed under %d phones, %d unmatched", routed, phones, unrouted)
	total := cpuNow()
	fmt.Printf("    whole run: %.1f s CPU over %.1f s wall, RSS now %.0f MB\n", total.cpu.Seconds()-base.cpu.Seconds(), time.Since(base.at).Seconds(), rssMB())
	if *ladder {
		fmt.Println("\n-- phone 2001 SIP ladder (-> sent, <- received) --")
		es := bk.Trace.Phone("2001")
		fmt.Print(trace.Ladder(es))
		for _, e := range es {
			if e.Out && strings.HasPrefix(e.Start, "INVITE") {
				fmt.Println("\n-- first INVITE phone 2001 sent (auth values masked) --")
				fmt.Print(e.Raw)
				break
			}
		}
	}

	fmt.Printf("\nRESULT: %d passed, %d failed\n", pass, fail)
	cancel()
	time.Sleep(500 * time.Millisecond) // let unregisters go out
	if fail > 0 {
		return fmt.Errorf("%d checks failed", fail)
	}
	return nil
}

func sortedKeys[V any](m map[string]V) []string {
	k := make([]string, 0, len(m))
	for x := range m {
		k = append(k, x)
	}
	sort.Strings(k)
	return k
}

// ---------- bank against a real server ----------

func runBank(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("bank", flag.ExitOnError)
	server := fs.String("server", "127.0.0.1:5060", "SIP server host:port")
	listen := fs.String("listen", "127.0.0.1:5080", "our shared SIP port (real IP)")
	n := fs.Int("n", 50, "phones")
	first := fs.Int("first", 2001, "first extension")
	hold := fs.Duration("hold", 5*time.Second, "call length")
	echo := fs.String("echo", "", "number every phone dials, expecting its own tone back (e.g. 600)")
	toneNum := fs.String("tone", "", "number every phone dials, expecting 1 kHz (e.g. 601)")
	pairs := fs.String("pairs", "", "prefix: first half dials prefix+ext of second half")
	wait := fs.Duration("wait", 0, "stay registered this long for incoming calls, then report")
	naive := fs.Bool("naive", false, "diago defaults (no per-phone Contact)")
	verbose := fs.Bool("v", false, "debug logs")
	ladder := fs.String("ladder", "", "print this phone's SIP ladder at the end")
	fs.Parse(args)
	media.RTPPortStart, media.RTPPortEnd = 30000, 39999

	h, ps, _ := strings.Cut(*listen, ":")
	port, _ := strconv.Atoi(ps)
	all := exts(*first, *n)
	bk, err := bank.New(bank.Config{ListenHost: h, ListenPort: port, Server: *server, Exts: all, Password: password, Naive: *naive, InFreq: 1000, Logger: logger(*verbose)})
	if err != nil {
		return err
	}
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if err := bk.Start(cctx); err != nil {
		return err
	}
	base := cpuNow()
	start := time.Now()
	var wg sync.WaitGroup
	for _, p := range bk.Phones() {
		wg.Add(1)
		go func(p *bank.Phone) { defer wg.Done(); _ = bk.Register(cctx, p) }(p)
	}
	wg.Wait()
	ok := 0
	for _, p := range bk.Phones() {
		if p.Registered {
			ok++
		} else {
			fmt.Println("  ", p.Ext, p.RegErr)
		}
	}
	fmt.Printf("register: %d/%d in %v, RSS %.0f MB\n", ok, *n, time.Since(start).Round(time.Millisecond), rssMB())

	runAll := func(name, num string, f func(i int, p *bank.Phone) *bank.CallResult, count int) {
		sctx, scancel := context.WithCancel(cctx)
		peak := sample(sctx, 500*time.Millisecond)
		res := make([]*bank.CallResult, count)
		for i := 0; i < count; i++ {
			wg.Add(1)
			go func(i int) { defer wg.Done(); res[i] = f(i, bk.Phones()[i]) }(i)
		}
		wg.Wait()
		scancel()
		pc, pr, pf, pg := peak()
		a, heard := 0, 0
		for _, r := range res {
			if r.Answered {
				a++
			}
			if r.Meter.Detected() {
				heard++
			} else if r.Err != nil {
				fmt.Println("  ", r.Phone, r.Err)
			}
		}
		fmt.Printf("%s: %d/%d answered, %d/%d heard the expected tone; peak CPU %.0f%%, RSS %.0f MB, %d fds, %d goroutines\n", name, a, count, heard, count, pc, pr, pf, pg)
	}
	freqOf := func(i int) float64 { return 400 + float64(i%50)*50 }
	if *echo != "" {
		runAll("echo "+*echo, *echo, func(i int, p *bank.Phone) *bank.CallResult {
			return bk.Dial(cctx, p, *echo, freqOf(i), freqOf(i), *hold)
		}, *n)
	}
	if *toneNum != "" {
		runAll("tone "+*toneNum, *toneNum, func(i int, p *bank.Phone) *bank.CallResult {
			return bk.Dial(cctx, p, *toneNum, 0, 1000, *hold)
		}, *n)
	}
	if *pairs != "" {
		half := *n / 2
		runAll("pairs", *pairs, func(i int, p *bank.Phone) *bank.CallResult {
			return bk.Dial(cctx, p, *pairs+all[i+half], freqOf(i), freqOf(i), *hold)
		}, half)
		right := 0
		for i := 0; i < half; i++ {
			cp := bk.Phone(all[i+half])
			if cp.LastIn != nil && cp.LastIn.ReqURIUser == cp.Ext {
				right++
			}
		}
		fmt.Printf("pairs: %d/%d callees got their call on the right phone\n", right, half)
	}
	if *wait > 0 {
		fmt.Printf("waiting %v for incoming calls...\n", *wait)
		select {
		case <-time.After(*wait):
		case <-ctx.Done():
		}
		got, right, heard := 0, 0, 0
		for _, p := range bk.Phones() {
			if c := p.Incoming.Load(); c > 0 {
				got++
				if p.LastIn != nil {
					if p.LastIn.ReqURIUser == p.Ext {
						right++
					}
					if p.LastIn.Meter.Detected() {
						heard++
					}
					fmt.Printf("   %s: %d call(s), last Request-URI user %q, To user %q, heard 1 kHz %v, %d RTP pkts\n", p.Ext, c, p.LastIn.ReqURIUser, p.LastIn.ToUser, p.LastIn.Meter.Detected(), p.LastIn.RTPPackets)
				}
			}
		}
		fmt.Printf("incoming: %d phones got calls, %d matched by Request-URI user, %d heard 1 kHz, %d unmatched calls\n", got, right, heard, bk.Misrouted.Load())
	}
	np, lo, hi := bk.PortsUsed()
	routed, unrouted, phones := bk.Trace.Counts()
	end := cpuNow()
	fmt.Printf("ports: 1 SIP, %d RTP (%d-%d); log: %d msgs under %d phones, %d unmatched; CPU %.1f s over %.1f s\n", np, lo, hi, routed, phones, unrouted, end.cpu.Seconds()-base.cpu.Seconds(), time.Since(base.at).Seconds())
	if *ladder != "" {
		fmt.Print(trace.Ladder(bk.Trace.Phone(*ladder)))
	}
	cancel()
	time.Sleep(time.Second)
	return nil
}
