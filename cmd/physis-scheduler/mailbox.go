package main

import (
	"context"
	"flag"
	"log"
	"time"

	"github.com/kuberoot-dev/physis/pkg/relay"
)

// The scheduler's part in the mailbox policy (deploy/mailbox-policy.yaml):
// it writes the mapping of identities to agents' ServiceAccounts that the
// policy reads, and it is the sweeper, the one ServiceAccount the policy
// lets delete messages addressed to others. Both off by default.
var (
	mailboxIdentities = flag.String("mailbox-identities", "", "write the ConfigMap of this name in -system-namespace mapping every substrate's identity to the user of its agent's ServiceAccount (-agent-sa-prefix + substrate name), for the mailbox policy (empty: off)")
	agentSAPrefix     = flag.String("agent-sa-prefix", relay.DefaultAgentPrefix, "agents' ServiceAccounts are named this prefix and the substrate's name")
	sweepMessages     = flag.Bool("sweep-messages", false, "delete expired relay messages in -system-namespace, whoever they are for (the sweeper of the mailbox policy)")
)

// runMailbox keeps the identity map current and sweeps, every interval.
func (s *scheduler) runMailbox(ctx context.Context) {
	if *mailboxIdentities == "" && !*sweepMessages {
		return
	}
	mb := &relay.Mailbox{C: s.c, Namespace: *systemNS}
	for i := 0; ; i++ {
		if *mailboxIdentities != "" {
			if changed, err := relay.SyncIdentityMap(ctx, s.c, *systemNS, *mailboxIdentities, *agentSAPrefix); err != nil {
				log.Printf("mailbox identities: %v", err)
			} else if changed {
				log.Printf("mailbox identities: %s updated", *mailboxIdentities)
			}
		}
		if *sweepMessages && i%30 == 0 {
			if n, err := mb.Sweep(ctx); err != nil {
				log.Printf("mailbox sweep: %v", err)
			} else if n > 0 {
				log.Printf("mailbox sweep: %d expired messages deleted", n)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(*interval):
		}
	}
}
