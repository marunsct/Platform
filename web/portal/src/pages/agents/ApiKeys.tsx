// SPDX-License-Identifier: Apache-2.0
// "API keys" of a service account: the organisation's keys for scripts. Loaded when asked for.
import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Plus } from "lucide-react";
import { useApp } from "../../app/context";
import { QueryView } from "../../app/states";
import type { Agent } from "../../lib/types";
import { Button, Dialog, OnceDialog, type Once } from "../../ui";
import { KeyTable, NewKeyDialog, keysQuery, type Holder } from "../account/ApiKeys";

export function AgentKeys({ tid, agent, onClose }: { tid: string; agent: Agent; onClose: () => void }) {
  const { ep } = useApp();
  const holder: Holder = { tid, id: agent.id, name: agent.name };
  const keys = useQuery(keysQuery(ep.client, holder));
  const [making, setMaking] = useState(false);
  const [secret, setSecret] = useState<Once | null>(null);
  return (
    <>
      <Dialog
        open
        onClose={onClose}
        size="lg"
        title={`API keys of ${agent.name}`}
        description="Each lets a script use one app as this service account, with only the permissions ticked. It stops working when the account loses the permission or is deactivated."
        footer={
          <>
            <Button onClick={onClose}>Done</Button>
            {agent.status === "active" ? (
              <Button variant="primary" icon={<Plus aria-hidden className="size-4" />} onClick={() => setMaking(true)}>
                New key
              </Button>
            ) : null}
          </>
        }
      >
        <QueryView query={keys} forbidden="manage API keys" rows={2}>
          {(rows) => <KeyTable rows={rows} holder={holder} />}
        </QueryView>
      </Dialog>
      {making ? <NewKeyDialog holder={holder} onClose={() => setMaking(false)} onMade={setSecret} /> : null}
      <OnceDialog secret={secret} onClose={() => setSecret(null)} />
    </>
  );
}
