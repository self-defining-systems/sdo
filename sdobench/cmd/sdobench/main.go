// Command sdobench injects realistic incidents into a Kubernetes application
// described by an app pack (examples/), lets an operator respond, and grades the
// outcome from what users saw: journeys driven against the app's entry, writes
// read back at the end, and a diff of the namespace.
package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/operator"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

func main() {
	if len(os.Args) >= 2 && os.Args[1] == "targets" {
		os.Exit(runTargets(os.Args[2:]))
	}
	if len(os.Args) >= 2 && os.Args[1] == "app" {
		os.Exit(runApp(os.Args[2:]))
	}
	if len(os.Args) >= 2 {
		switch os.Args[1] {
		case "templates":
			os.Exit(runTemplates(os.Args[2:]))
		case "instances":
			os.Exit(runInstances(os.Args[2:]))
		case "composites":
			os.Exit(runComposites(os.Args[2:]))
		case "catalog":
			os.Exit(runCatalog(os.Args[2:]))
		case "view":
			os.Exit(runView(os.Args[2:]))
		case "view-check":
			os.Exit(runViewCheck(os.Args[2:]))
		case "inject-instance", "undo-instance", "active-instance":
			os.Exit(runInstance(os.Args[1], os.Args[2:]))
		case "check-instance":
			os.Exit(runCheckInstance(os.Args[2:]))
		}
	}
	if len(os.Args) >= 2 && os.Args[1] == "check" {
		os.Exit(runCheck(os.Args[2:]))
	}
	if len(os.Args) >= 2 && os.Args[1] == "operate" {
		os.Exit(runOperate(os.Args[2:]))
	}
	if len(os.Args) >= 2 {
		switch os.Args[1] {
		case "run":
			os.Exit(runOne(os.Args[2:]))
		case "suite":
			os.Exit(runSuite(os.Args[2:]))
		case "worker":
			os.Exit(runWorker(os.Args[2:]))
		case "report":
			os.Exit(runReport(os.Args[2:]))
		case "host":
			os.Exit(runHost(os.Args[2:]))
		case "pod-room":
			os.Exit(runPodRoom(os.Args[2:]))
		case "smoke":
			os.Exit(runSmoke(os.Args[2:]))
		case "load":
			os.Exit(runLoad(os.Args[2:]))
		case "audit":
			os.Exit(runAudit(os.Args[2:]))
		case "pack":
			os.Exit(runPack(os.Args[2:]))
		case "fault":
			os.Exit(runFault(os.Args[2:]))
		case "lanes":
			os.Exit(runLanes(os.Args[2:]))
		case "recover":
			os.Exit(runRecover(os.Args[2:]))
		case "version":
			os.Exit(runVersion(os.Args[2:]))
		}
	}
	if len(os.Args) < 2 || os.Args[1] != "list" || len(os.Args) > 4 {
		fmt.Fprintln(os.Stderr, "usage: sdobench list [--pack DIR] | sdobench templates list [--json|--grid] [--pack DIR] | sdobench instances --targets F [--pack DIR] | sdobench inject-instance|undo-instance|active-instance --file F --id ID [--pack DIR] | sdobench check-instance --file F --id ID [--pack DIR --namespace NS] | sdobench check [--url U | --pack DIR --namespace NS] [--duration D --rate R] | sdobench app up|down --pack DIR --namespace NS | sdobench recover --namespace NS [--pack DIR] | sdobench version | sdobench operate --name X [--namespace NS --nodeport N --duration D] | sdobench run --fault TEMPLATE@TARGET | --instance-file F [--instance ID --set k=v] --operator O [--namespace NS --nodeport N --seed S --pack DIR --ready-for D --ready-cmd C --ready-timeout D] | sdobench suite [--pairs fault;op,... | --instances-file F [--templates a,b] | --pack DIR --discover] [--operators o,... --repeats N --parallel K] | sdobench report DIR | sdobench view [--open --watch --addr A] | sdobench view-check DIR | sdobench catalog export|stats ... | sdobench pack init|check|load|report ... | sdobench fault new|lint|check|admit|triggers ... (onboarding a new app: .agents/skills/onboard-app)")
		os.Exit(2)
	}
	pack, err := loadPack("")
	if len(os.Args) == 4 && os.Args[2] == "--pack" {
		pack, err = loadPack(os.Args[3])
	}
	if err == nil {
		err = loadEntries(pack)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	fmt.Println("Templates:")
	printEntries(os.Stdout, template.All())
	fmt.Println("Actions:")
	for _, a := range action.All() {
		s := a.Spec()
		fmt.Printf("  %-31s [%s, %s, blast %s] %s\n", s.Name, strings.Join(s.Targets, "|"), s.Persistence, s.Blast, s.Describe)
	}
	fmt.Println("Default faults (sdobench suite without --pairs):")
	for _, f := range defaultFaults {
		fmt.Println("  " + f)
	}
	fmt.Println("Operators:")
	for _, o := range operator.All() {
		fmt.Printf("  %-24s %s\n", o.Name(), o.Describe())
	}
}
