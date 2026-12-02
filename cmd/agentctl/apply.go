package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
)

type legAnswer struct {
	Present bool     `json:"present"`
	Tools   []string `json:"tools"`
	Inputs  []string `json:"inputs"`
}

type dryRunAnswer struct {
	Hash string `json:"hash"`
	Legs struct {
		PrivateData    legAnswer `json:"private_data"`
		UntrustedInput legAnswer `json:"untrusted_input"`
		Outbound       legAnswer `json:"outbound"`
	} `json:"legs"`
	DocumentsChecked bool `json:"documents_checked"`
}

type versionAnswer struct {
	Hash  string `json:"hash"`
	State string `json:"state"`
}

func validate(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	return submit("validate", true, args, getenv, stdout, stderr)
}

func apply(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	return submit("apply", false, args, getenv, stdout, stderr)
}

// submit checks nothing of what the files hold. A document that was not
// given is sent as missing, and the API is what refuses the request.
func submit(command string, dryRun bool, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("agentctl "+command, flag.ContinueOnError)
	flags.SetOutput(stderr)
	specFile := flags.String("f", "", "spec file, written in YAML (required)")
	threatModel := flags.String("threat-model", "", "threat model file, written in YAML")
	designRecord := flags.String("design-record", "", "design record file, written in YAML")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return exitUsage
	}
	fail := func(code int, format string, a ...any) int {
		say(stderr, "agentctl %s: %s\n", command, fmt.Sprintf(format, a...))
		return code
	}
	switch {
	case flags.NArg() > 0:
		return fail(exitUsage, "unexpected argument %q", flags.Arg(0))
	case *specFile == "":
		return fail(exitUsage, "-f is required")
	}
	api, err := newClient(getenv)
	if err != nil {
		return fail(exitUsage, "%s", err)
	}

	body := map[string]json.RawMessage{}
	for _, part := range []struct{ field, file string }{
		{"spec", *specFile},
		{"threat_model", *threatModel},
		{"design_record", *designRecord},
	} {
		if part.file == "" {
			continue
		}
		src, err := os.ReadFile(part.file)
		if err != nil {
			return fail(exitFailure, "%s", err)
		}
		converted, err := yamlToJSON(src)
		if err != nil {
			return fail(exitFailure, "%s: %s", part.file, err)
		}
		body[part.field] = converted
	}

	// The name is read only because the path of the request carries it.
	var named struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(body["spec"], &named); err != nil || named.Name == "" {
		return fail(exitFailure, "%s: the spec states no name, which the path of the request needs", *specFile)
	}
	path := "/v1/agents/" + url.PathEscape(named.Name) + "/versions"
	if dryRun {
		path += "?dry_run=true"
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return fail(exitFailure, "%s", err)
	}

	status, answer, err := api.post(context.Background(), path, payload)
	if err != nil {
		return fail(exitFailure, "%s", err)
	}
	if status != http.StatusOK && status != http.StatusCreated {
		refusal(stderr, command, status, answer)
		return exitFailure
	}

	if dryRun {
		var out dryRunAnswer
		if err := json.Unmarshal(answer, &out); err != nil || out.Hash == "" {
			return fail(exitFailure, "the API answered %d with a body that is not a dry run result", status)
		}
		printDryRun(stdout, out)
		return 0
	}
	var out versionAnswer
	if err := json.Unmarshal(answer, &out); err != nil || out.Hash == "" {
		return fail(exitFailure, "the API answered %d with a body that is not a version", status)
	}
	say(stdout, "hash: %s\nstate: %s\n", out.Hash, out.State)
	return 0
}

func printDryRun(w io.Writer, out dryRunAnswer) {
	say(w, "hash: %s\n", out.Hash)
	present := 0
	for _, leg := range []struct {
		name string
		leg  legAnswer
	}{
		{"private_data", out.Legs.PrivateData},
		{"untrusted_input", out.Legs.UntrustedInput},
		{"outbound", out.Legs.Outbound},
	} {
		if !leg.leg.Present {
			continue
		}
		present++
		var formedBy []string
		if len(leg.leg.Inputs) > 0 {
			formedBy = append(formedBy, "inputs "+strings.Join(leg.leg.Inputs, ", "))
		}
		if len(leg.leg.Tools) > 0 {
			formedBy = append(formedBy, "tools "+strings.Join(leg.leg.Tools, ", "))
		}
		say(w, "leg %s: %s\n", leg.name, strings.Join(formedBy, "; "))
	}
	if present == 0 {
		say(w, "legs: none\n")
	}
	checked := "no"
	if out.DocumentsChecked {
		checked = "yes"
	}
	say(w, "documents checked: %s\n", checked)
}
