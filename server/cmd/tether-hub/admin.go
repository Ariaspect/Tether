package main

import (
	"context"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"

	hubv1 "github.com/kheesu/tether/server/gen/tether/hub/v1"
	"github.com/kheesu/tether/server/gen/tether/hub/v1/hubv1connect"
	"github.com/kheesu/tether/server/hub"

	"github.com/kheesu/tether/server/internal/l10n"
)

// admin runs an owner's command against the running hub's admin socket.
func admin(defaultData, cmd string, args []string) error {
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	dataDir := fs.String("data", defaultData, "the hub's state directory")
	fs.Parse(args)
	want := map[string]int{"pairings": 0, "devices": 0, "approve": 1, "deny": 1, "revoke": 1}
	n, ok := want[cmd]
	if !ok || fs.NArg() != n {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}

	socket := hub.AdminSocket(*dataDir)
	httpClient := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "unix", socket)
		},
	}}
	client := connect.NewClient(connecthttp.NewTransport(httpClient, "http://hub"))
	devices := hubv1connect.NewDeviceServiceClient(client)
	nodesClient := hubv1connect.NewNodeServiceClient(client)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	out := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	defer out.Flush()
	switch cmd {
	case "pairings":
		res, err := devices.ListPairings(ctx, &hubv1.ListPairingsRequest{})
		if err != nil {
			return err
		}
		enrollRes, err := nodesClient.ListNodeEnrollments(ctx, &hubv1.ListNodeEnrollmentsRequest{})
		if err != nil {
			return err
		}
		if len(res.Pairings) == 0 && len(enrollRes.Enrollments) == 0 {
			fmt.Println(l10n.T("No devices or nodes are waiting for approval"))
			return nil
		}
		if len(res.Pairings) > 0 {
			fmt.Fprintln(out, "CODE\tDEVICE\tKIND\tFROM\tVERIFIED\tEXPIRES")
			for _, p := range res.Pairings {
				verified := fmt.Sprint(p.Proven)
				if p.Kind == hubv1.DeviceKind_DEVICE_KIND_PASSWORD_TOTP {
					verified = l10n.T("after approval")
				}
				fmt.Fprintf(out, "%s\t%s\t%s\t%s\t%s\t%s\n", p.Code, p.Title, kind(p.Kind), p.RemoteAddr, verified,
					time.Until(p.ExpireTime.AsTime()).Round(time.Second))
			}
		}
		if len(enrollRes.Enrollments) > 0 {
			if len(res.Pairings) > 0 {
				fmt.Fprintln(out)
			}
			fmt.Fprintln(out, "CODE\tNODE\tROLE\tPLATFORM\tFROM\tVERIFIED\tEXPIRES")
			for _, e := range enrollRes.Enrollments {
				platform := ""
				if e.Metadata != nil {
					platform = fmt.Sprintf("%s/%s (%s@%s)", e.Metadata.Os, e.Metadata.Arch, e.Metadata.User, e.Metadata.Hostname)
				}
				fmt.Fprintf(out, "%s\t%s\t%s\t%s\t%s\t%v\t%s\n", e.Code, e.Title, role(e.Role), platform, e.RemoteAddr, e.Proven,
					time.Until(e.ExpireTime.AsTime()).Round(time.Second))
			}
		}
	case "approve", "deny":
		approve := cmd == "approve"
		ref := fs.Arg(0)
		_, err := devices.DecidePairing(ctx, &hubv1.DecidePairingRequest{Pairing: ref, Approve: approve})
		if err != nil && connect.CodeOf(err) == connect.CodeNotFound {
			res, enrollErr := nodesClient.DecideNodeEnrollment(ctx, &hubv1.DecideNodeEnrollmentRequest{
				Enrollment: ref,
				Approve:    approve,
				Code:       ref,
			})
			if enrollErr != nil {
				return enrollErr
			}
			if approve && res.Node != nil {
				fmt.Printf(l10n.T("Approved node %s (%s)\n"), res.Node.Title, strings.TrimPrefix(res.Node.Name, "nodes/"))
			} else {
				fmt.Println(map[string]string{"approve": l10n.T("Approved"), "deny": l10n.T("Denied")}[cmd])
			}
			return nil
		}
		if err != nil {
			return err
		}
		fmt.Println(map[string]string{"approve": l10n.T("Approved"), "deny": l10n.T("Denied")}[cmd])
	case "devices":
		res, err := devices.ListDevices(ctx, &hubv1.ListDevicesRequest{})
		if err != nil {
			return err
		}
		fmt.Fprintln(out, "DEVICE\tTITLE\tKIND\tPAIRED\tLAST SEEN")
		for _, d := range res.Devices {
			fmt.Fprintf(out, "%s\t%s\t%s\t%s\t%s\n", strings.TrimPrefix(d.Name, "devices/"), d.Title, kind(d.Kind),
				d.CreateTime.AsTime().Local().Format(time.DateTime), d.LastSeenTime.AsTime().Local().Format(time.DateTime))
		}
	case "revoke":
		name := fs.Arg(0)
		if !strings.HasPrefix(name, "devices/") {
			name = "devices/" + name
		}
		if _, err := devices.RevokeDevice(ctx, &hubv1.RevokeDeviceRequest{Name: name}); err != nil {
			return err
		}
		fmt.Println(l10n.T("Removed"), name)
	}
	return nil
}

// role names who enrolls; approving an entry trusts it to sign the roster.
func role(r hubv1.EnrollmentRole) string {
	return map[hubv1.EnrollmentRole]string{
		hubv1.EnrollmentRole_ENROLLMENT_ROLE_NODE:  "node",
		hubv1.EnrollmentRole_ENROLLMENT_ROLE_ENTRY: "entry (signs the roster)",
	}[r]
}

func kind(k hubv1.DeviceKind) string {
	return map[hubv1.DeviceKind]string{
		hubv1.DeviceKind_DEVICE_KIND_PASSKEY:       "passkey",
		hubv1.DeviceKind_DEVICE_KIND_DEVICE_KEY:    "device key",
		hubv1.DeviceKind_DEVICE_KIND_PASSWORD_TOTP: l10n.T("password + TOTP"),
	}[k]
}
