"use client";
import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import type { DiscussionClient } from "@/lib/discussions-api";
import type { DiscussionReceipt, Question } from "@/lib/discussions-contract";
import Link from "./document-policy-link";
import { SessionGate, RequestError } from "./account";
import { Button } from "./ui/button";
import { Label } from "./ui/label";
import { Textarea } from "./ui/textarea";
import {
  useProductIdentity,
  useProductCommand,
  ProductFeedback,
  ProductPages,
  ProductTextForm,
} from "./discussions-controls";
type Props = {
  space: "student" | "instructor" | "staff";
  client: DiscussionClient;
  batchId?: string;
  questionId?: string;
};
export function DiscussionWorkspace(props: Props) {
  const { account, identity } = useProductIdentity();
  return (
    <SessionGate
      roles={
        props.space === "student"
          ? ["student"]
          : props.space === "instructor"
            ? ["instructor", "super_admin"]
            : ["super_admin"]
      }
      returnTo={base(props.space)}
    >
      {account && <DiscussionContent key={identity} {...props} />}
    </SessionGate>
  );
}
function base(space: Props["space"]) {
  return `${space === "student" ? "/learn" : space === "instructor" ? "/teach" : "/staff"}/questions`;
}
function DiscussionContent(props: Props) {
  if (props.batchId && props.questionId)
    return (
      <QuestionDetail
        {...props}
        batchId={props.batchId}
        questionId={props.questionId}
      />
    );
  if (props.batchId) return <QuestionList {...props} batchId={props.batchId} />;
  return <BatchList {...props} />;
}
function BatchList({ client, space }: Props) {
  const { controller, identity } = useProductIdentity();
  const [cursor, setCursor] = useState<string>();
  const q = useQuery({
    queryKey: ["discussions", identity, "batches", cursor],
    queryFn: () => controller.request(() => client.batches({ cursor })),
  });
  return (
    <section className="space-y-5">
      <h2 className="text-2xl font-semibold">Batch questions</h2>
      <p>Choose a current purchased or assigned batch.</p>
      {q.isFetching ? (
        <p role="status">Loading batches...</p>
      ) : q.isError ? (
        <RequestError error={q.error} retry={() => void q.refetch()} />
      ) : (
        q.data && (
          <>
            <ul className="space-y-3">
              {q.data.items.map((b) => (
                <li key={b.id}>
                  <Link className="underline" href={`${base(space)}/${b.id}`}>
                    {b.title}
                  </Link>
                </li>
              ))}
            </ul>
            {!q.data.items.length && <p>No accessible batches on this page.</p>}
            <ProductPages
              cursor={cursor}
              next={q.data.next_cursor}
              onChange={setCursor}
            />
          </>
        )
      )}
    </section>
  );
}
function QuestionList({ client, space, batchId }: Props & { batchId: string }) {
  const { controller, identity, account } = useProductIdentity();
  const [cursor, setCursor] = useState<string>(),
    [hidden, setHidden] = useState(false);
  const q = useQuery({
    queryKey: ["discussions", identity, batchId, cursor, hidden],
    queryFn: () =>
      controller.request(() => client.questions(batchId, { cursor, hidden })),
  });
  const command = useProductCommand<DiscussionReceipt>(() => q.refetch());
  return (
    <section className="space-y-6">
      <Link className="underline" href={base(space)}>
        All batches
      </Link>
      <h2 className="text-2xl font-semibold">Questions for this batch</h2>
      <Button
        variant="outline"
        disabled={q.isFetching || command.working}
        onClick={() => void q.refetch()}
      >
        Refresh questions
      </Button>
      {account?.role === "super_admin" && (
        <Label>
          <input
            type="checkbox"
            checked={hidden}
            onChange={(e) => {
              setHidden(e.target.checked);
              setCursor(undefined);
            }}
          />{" "}
          Include hidden questions
        </Label>
      )}
      <ProductFeedback
        command={command}
        message={command.receipt ? "Question saved." : undefined}
      />
      {q.isFetching ? (
        <p role="status">Loading questions...</p>
      ) : q.isError ? (
        <RequestError error={q.error} />
      ) : (
        q.data && (
          <>
            <ul className="space-y-4">
              {q.data.items.map((v) => (
                <li className="rounded-lg border p-4" key={v.id}>
                  <Link
                    className="font-semibold underline"
                    href={`${base(space)}/${batchId}/${v.id}`}
                  >
                    {v.title}
                  </Link>
                  <p className="text-sm text-muted-foreground">
                    Revision {v.revision}
                    {v.hidden ? ", hidden" : ""}
                  </p>
                </li>
              ))}
            </ul>
            {!q.data.items.length && <p>No visible questions on this page.</p>}
            <ProductPages
              cursor={cursor}
              next={q.data.next_cursor}
              onChange={setCursor}
            />
            {account?.role === "student" && (
              <div className="rounded-lg border p-5">
                <h3 className="mb-4 font-semibold">Ask your instructor</h3>
                <ProductTextForm
                  key={command.receipt?.question_id ?? "new"}
                  id="ask"
                  submit="Post question"
                  disabled={command.busy}
                  onSave={(v) =>
                    command.run((csrf, key) =>
                      client.ask(batchId, v, csrf, key),
                    )
                  }
                />
              </div>
            )}
          </>
        )
      )}
    </section>
  );
}
function QuestionDetail({
  client,
  space,
  batchId,
  questionId,
}: Props & { batchId: string; questionId: string }) {
  const { controller, identity, account } = useProductIdentity();
  const [cursor, setCursor] = useState<string>(),
    [history, setHistory] = useState(false);
  const superadmin = account?.role === "super_admin";
  const q = useQuery({
    queryKey: ["discussions", identity, batchId, questionId, cursor],
    queryFn: () =>
      controller.request(async () => ({
        question: await client.question(batchId, questionId),
        replies: await client.replies(batchId, questionId, {
          cursor,
          hidden: superadmin,
        }),
      })),
  });
  const command = useProductCommand<DiscussionReceipt>(() => q.refetch());
  const item = q.data?.question;
  return (
    <section className="space-y-6">
      <Link className="underline" href={`${base(space)}/${batchId}`}>
        Batch questions
      </Link>
      <Button
        variant="outline"
        disabled={q.isFetching || command.working}
        onClick={() => void q.refetch()}
      >
        Refresh questions
      </Button>
      <ProductFeedback
        command={command}
        message={
          command.receipt
            ? `Change saved at revision ${command.receipt.revision}.`
            : undefined
        }
      />
      {q.isFetching ? (
        <p role="status">Loading question...</p>
      ) : q.isError ? (
        <RequestError error={q.error} />
      ) : (
        item &&
        q.data && (
          <>
            <article className="space-y-3">
              <h2 className="text-2xl font-semibold break-words">
                {item.title}
              </h2>
              <p className="whitespace-pre-wrap break-words">{item.body}</p>
              <p className="text-sm text-muted-foreground">
                Revision {item.revision}
                {item.hidden ? ", hidden from learners" : ""}
              </p>
            </article>
            {account?.role === "student" && item.allowed_actions.edit && (
              <details>
                <summary>Edit your question</summary>
                <ProductTextForm
                  key={item.revision}
                  id="edit-question"
                  submit="Save question"
                  initial={item}
                  disabled={command.busy}
                  onSave={(v) =>
                    command.run((csrf, key) =>
                      client.edit(
                        batchId,
                        questionId,
                        { ...v, expected_revision: item.revision },
                        csrf,
                        key,
                      ),
                    )
                  }
                />
              </details>
            )}
            <h3 className="text-xl font-semibold">Instructor replies</h3>
            {!q.data.replies.items.length && (
              <p>No visible replies on this page.</p>
            )}
            {q.data.replies.items.map((reply) => (
              <article
                key={reply.id}
                className="space-y-3 rounded-lg border p-4"
              >
                <p className="whitespace-pre-wrap break-words">{reply.body}</p>
                {reply.hidden && <p>Hidden from learners</p>}
                {(account?.role === "instructor" || superadmin) &&
                  reply.can_edit && (
                    <details>
                      <summary>Edit your reply</summary>
                      <ProductTextForm
                        key={item.revision}
                        id={`edit-${reply.id}`}
                        title={false}
                        bodyLabel="Reply"
                        submit="Save reply"
                        disabled={command.busy}
                        initial={{ title: "", body: reply.body }}
                        onSave={(v) =>
                          command.run((csrf, key) =>
                            client.editReply(
                              batchId,
                              questionId,
                              reply.id,
                              {
                                body: v.body,
                                expected_revision: item.revision,
                              },
                              csrf,
                              key,
                            ),
                          )
                        }
                      />
                    </details>
                  )}
                {superadmin && (
                  <Moderation
                    item={item}
                    reply={{ id: reply.id, hidden: reply.hidden }}
                    disabled={command.busy}
                    submit={(reason, hidden) =>
                      command.run((csrf, key) =>
                        client.moderate(
                          batchId,
                          questionId,
                          {
                            reason,
                            hidden,
                            reply_id: reply.id,
                            expected_revision: item.revision,
                          },
                          csrf,
                          key,
                        ),
                      )
                    }
                  />
                )}
              </article>
            ))}
            <ProductPages
              cursor={cursor}
              next={q.data.replies.next_cursor}
              onChange={setCursor}
            />
            {(account?.role === "instructor" || superadmin) &&
              item.allowed_actions.reply && (
                <ProductTextForm
                  key={item.revision}
                  id="reply"
                  title={false}
                  bodyLabel="Reply"
                  submit="Post reply"
                  disabled={command.busy}
                  onSave={(v) =>
                    command.run((csrf, key) =>
                      client.reply(
                        batchId,
                        questionId,
                        { body: v.body, expected_revision: item.revision },
                        csrf,
                        key,
                      ),
                    )
                  }
                />
              )}{" "}
            {superadmin && item.allowed_actions.moderate && (
              <>
                <Moderation
                  item={item}
                  disabled={command.busy}
                  submit={(reason, hidden) =>
                    command.run((csrf, key) =>
                      client.moderate(
                        batchId,
                        questionId,
                        { reason, hidden, expected_revision: item.revision },
                        csrf,
                        key,
                      ),
                    )
                  }
                />
                <Button variant="outline" onClick={() => setHistory(!history)}>
                  {history ? "Close audit history" : "View audit history"}
                </Button>
                {history && (
                  <QuestionHistory
                    key={item.revision}
                    client={client}
                    batch={batchId}
                    question={questionId}
                  />
                )}
              </>
            )}
          </>
        )
      )}
    </section>
  );
}
function Moderation({
  item,
  reply,
  disabled,
  submit,
}: {
  item: Question;
  reply?: { id: string; hidden: boolean };
  disabled: boolean;
  submit: (reason: string, hidden: boolean) => void;
}) {
  const [reason, setReason] = useState("");
  const id = `moderate-${reply?.id ?? item.id}`,
    hidden = reply?.hidden ?? item.hidden;
  return (
    <form
      className="space-y-3 rounded-lg border p-4"
      onSubmit={(e) => {
        e.preventDefault();
        submit(reason, !hidden);
      }}
    >
      <fieldset disabled={disabled} className="space-y-3">
        <Label htmlFor={id}>Moderation reason</Label>
        <Textarea
          id={id}
          required
          maxLength={1000}
          value={reason}
          onChange={(e) => setReason(e.target.value)}
        />
        <p className="text-sm">
          The original text and this reason remain in the restricted audit
          history.
        </p>
        <Button type="submit" variant="outline">
          {hidden ? "Restore" : "Hide"} {reply ? "reply" : "question"}
        </Button>
      </fieldset>
    </form>
  );
}
function QuestionHistory({
  client,
  batch,
  question,
}: {
  client: DiscussionClient;
  batch: string;
  question: string;
}) {
  const { controller, identity } = useProductIdentity();
  const [cursor, setCursor] = useState<string>();
  const q = useQuery({
    queryKey: ["discussion-history", identity, question, cursor],
    queryFn: () =>
      controller.request(() => client.history(batch, question, { cursor })),
  });
  if (q.isFetching) return <p role="status">Loading audit history...</p>;
  if (q.isError)
    return <RequestError error={q.error} retry={() => void q.refetch()} />;
  return (
    q.data && (
      <section className="space-y-4">
        <h3 className="font-semibold">Audit history</h3>
        {q.data.items.map((v) => (
          <article className="rounded-lg border p-4" key={v.id}>
            <p>
              Revision {v.revision}, {v.kind}, {v.hidden ? "hidden" : "visible"}
            </p>
            <p className="whitespace-pre-wrap break-words">{v.title}</p>
            <p className="whitespace-pre-wrap break-words">{v.body}</p>
            {v.reason && (
              <p className="whitespace-pre-wrap break-words">
                Reason: {v.reason}
              </p>
            )}
          </article>
        ))}
        <ProductPages
          cursor={cursor}
          next={q.data.next_cursor}
          onChange={setCursor}
        />
      </section>
    )
  );
}
