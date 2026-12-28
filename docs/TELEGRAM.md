# Telegram: read and answer your agents from your phone

An agent finishes its turn, or asks you something, while you are out. CuliBox can send that to your phone, through a Telegram bot of your own. You reply in Telegram, and your reply goes into that session.

It is off until you set it up, and then off for every project until you choose. Read [What leaves your machine](#what-leaves-your-machine) and [The risks](#the-risks) before you turn it on.

## What you need

- **A Telegram account** on your phone.
- **The encrypted store**, because the bot's token is kept there. See [Store](STORE.md).
- **A way out to the internet.** CuliBox calls `api.telegram.org`. Nothing calls in: you open no port.
- **Claude Code sessions.** CuliBox does not know when another agent waits, so for its projects the page says "Not available for this agent".

Only for the **Open CuliBox** button, your phone must be able to open CuliBox. See [Remote access](REMOTE-ACCESS.md). Reading and answering work without it.

## Set it up

1. **Make a bot.** In Telegram, open [@BotFather](https://t.me/BotFather), send `/newbot` and answer its two questions. It gives you a token.
2. **Connect it.** In CuliBox, open **Settings → Telegram**, paste the token and press **Connect**.
3. **Connect your phone.** Scan the code (or press **Open in Telegram**), then press **Start** in Telegram. The code works once, for 10 minutes. The page now says "Connected to" and a name. If that is not you, press **Not me**.
4. **Look at the address.** The **Open CuliBox** button uses it. The page fills in the address of your browser. `127.0.0.1` or `localhost` does not work on a phone: write the address your phone uses.
5. **Choose what each project may do.** Nothing is sent before you do this.

| Level | What goes to your phone | What you can do there |
|---|---|---|
| **Off** (at the start) | Nothing | Nothing |
| **Name only** | The project, the session's name, and that it waits for you | Open CuliBox at that session |
| **Read** | Also what the agent said | The same |
| **Read and answer** | The same | Answer |

**Sessions on Host** need one more yes, one time for all projects: **Answer Host sessions too**. Text you send there can run commands on this machine with your rights. Without that yes you can read a Host session on your phone, but not answer it.

Two projects can share one box (the same folder, account and access). Each can then read the other's conversation, so the lower of the two levels counts for both.

## When a message comes

- **Only when you are away.** Away means that nobody typed, clicked or tapped in CuliBox, on any device, for 10 minutes. You can change that time on the page.
- **While you are away,** each session that waits for longer than 30 seconds sends a message. A session whose background task still runs is not waiting.
- **What waited already when you left** comes as one message, with a button for each session.
- **When you are back** at CuliBox, nothing new is sent. You can still answer what is in the chat.
- **At most 20 messages an hour** for one session. Then one line says so, and that session is silent for an hour.

`/status` shows at any time which sessions wait and which work.

## Answer

**Reply to the message** in Telegram, so that CuliBox knows which session you mean. If you write without a reply, it asks "For which one?".

- **The agent finished its turn.** Your reply is its next message. CuliBox first clears what is half typed in that terminal, so that text is lost.
- **The agent asks a question.** Tap a number, or reply with your own words. With several questions you see your answers at the end, with **Send** and **Start over**. Nothing goes to the agent before **Send**.
- **The agent asks to run a command.** **Deny** says no. **Allow once** exists only for a Host session, and only when you can see the whole command. For a session in a box, open CuliBox ([why](#the-risks)).

You can answer a message for 7 days, as long as the session still waits for that same thing. CuliBox takes text only: no photos, files or voice messages. Text that starts with `!` or `/` is refused, because it would run a command.

CuliBox says what happened with each answer:

| It says | What it means |
|---|---|
| `✓ Sent to …` | The agent has your answer. |
| `Not seen by the agent yet.` | CuliBox typed it, but the agent has not taken it after 15 seconds. Look in CuliBox before you send it again. |
| `It is not waiting for this any more.` | The session has gone on, or somebody answered in CuliBox. Nothing was typed. |
| `The question was closed, your answer was not sent.` | The question is gone from the terminal and the agent has no answer. Open CuliBox and write it there. |
| `Answers are off for this project.` | The project is not at **Read and answer**. |
| `Answers to Host sessions are off.` | **Answer Host sessions too** is not on. |
| `This message is not the one CuliBox sent.` | The text in the chat was changed after CuliBox sent it. Somebody else may have your bot's token: [make a new one](#if-something-is-wrong). |

**What your phone cannot do:** start a session, write to a session that does not wait, change a setting, approve what an app may do, or turn CuliBox on again after a pause.

## What your apps can tell you

Most apps that are on in a project can send three things: a run failed, its approval ended, its report is ready. The [security patch app](FEATURES.md#security-patch-app), `1patch`, and the [skill review app](FEATURES.md#skill-review-app), `1skill`, speak [only when needed](#an-app-that-speaks-only-when-needed). Tick the app under the project on the Telegram page. The project must be at **Name only** or higher.

- These messages come at once, also when you are at the desk. You asked for them.
- At **Name only** you get the app's name and what happened. From **Read** on you also get what kind of failure it was and at which step, or how many findings of the report are open.
- **The reason itself and the report stay in CuliBox.** A reason can hold a piece of a program's error output, and a secret that was cut in half there would not be masked. So Telegram gets only CuliBox's own words. Open CuliBox to read the rest.
- A trial run sends nothing. A skipped run sends nothing either, except in the case below.
- There is nothing to answer.
- When CuliBox cannot reach Telegram for more than 24 hours, a message is dropped and not sent again. The app's card in CuliBox still shows what needs you.

### An app that speaks only when needed

The security patch app and the skill review app do not say that their report is ready. They send these:

| It says | When |
|---|---|
| `3 things need you`, `1 thing needs you` | A run found something new for you. There is one message for the run, not one for each thing. |
| `run failed` | A run failed. A failure like the one just before it, on the same day, is not told again. |
| `waiting for you to confirm it` | The app is paused until you confirm it in CuliBox, so it does nothing. Told once a day. |
| `has not looked for 24 hours` | No run succeeded for 24 hours, and no failure or wait told you. It is said again after each further 24 hours. CuliBox first waits half an hour, so that a computer that just woke can catch up. Not said while you have stopped the box VM yourself. |
| `approval ended` | The same as for other apps. |

From **Read** on, a failed run also says what kind of failure it was and at which step, and an ended approval says when it ended. The other messages only ask you to open CuliBox. No name of a repository, an alert or a skill is sent.

## What leaves your machine

What CuliBox sends goes to Telegram's servers. Telegram stores it there. Chats with a bot are **not** end-to-end encrypted, so Telegram can read them.

| Level | What Telegram gets |
|---|---|
| **Name only** | The names of the project, the session and the app, and what happened ("Waits for you", "run failed", "3 things need you"). |
| **Read** and **Read and answer** | Also the agent's last message, its question with the choices, or the command it wants to run. For an app: the kind of failure and the step, or the number of open findings. A long text is cut in the middle, and **Show all** sends more of it. |
| All of them | The address of CuliBox, if you set one: it is in the button. |

- **Secrets are masked, but not every one.** CuliBox hides the kinds it knows: private keys, AWS keys, GitHub tokens and Anthropic keys. It does not see a password in a sentence. Keep a project whose agent shows secrets at **Name only** or **Off**.
- **Your phone can show the text on its locked screen.** Turn message previews off in Telegram's notification settings if other people can see your phone.
- **Messages stay in the chat** after you disconnect. Delete the chat in Telegram to remove them.

## The risks

**Whoever has your Telegram account can answer your agents.** They can do it in every project at **Read and answer**, for each session that waits. An answer starts a new turn, and the next message comes to them too. So if the agent runs commands without asking (bypass), they can keep giving it orders. They cannot start a session or reach a project at a lower level.

- Turn on [two-step verification](https://telegram.org/faq#q-how-does-2-step-verification-work) and a passcode in Telegram.
- Give **Read and answer** only to projects where you need it.

**Whoever has the bot's token can read what the bot sent,** old messages too. They can also take your answers and your `/pause` away before CuliBox gets them. They cannot answer as you. CuliBox keeps the token only in the encrypted store and in its own memory, and no box ever gets it. An agent on Host runs as you, so it can read the store while that is open.

**What an agent writes can be wrong, or a lie.** Everything an agent wrote is inside the quote of a message; the lines outside it are CuliBox's own. An agent in a box can also change what another session of the same project and folder seems to say. That is why **Allow once** does not exist for a session in a box: you could allow another command than the one you read. A text answer never allows a command.

**CuliBox cannot tell your phone that it is down.** If the machine is off, sleeps or has no internet, or the store is locked after a restart, you get nothing, and silence looks like "all is well".

## Stop it

| What you do | What happens |
|---|---|
| Send `/pause` in Telegram | Everything stops at once. Only CuliBox can turn it on again. |
| **Pause** on the Telegram page | The same. |
| Lock the encrypted store (**Lock now**, or `culibox store lock`) | The same, until you unlock it. Not on macOS: there the store has no lock, so use **Pause**. |
| **Disconnect** on the Telegram page | CuliBox forgets the bot, you and all levels. |

What you send while it is paused or locked is **not** used later. The chat says so when it starts again.

**If you lose your phone:** press **Pause** in CuliBox. Then open Telegram on another device and end the phone's session under **Settings → Devices**. Press **Resume** only after that.

## After a restart

CuliBox reads the token from the encrypted store when it starts.

- **The store is open:** Telegram goes on by itself. You can still answer the messages in the chat.
- **The store is locked** (on Linux after a reboot, or when its time is over): nothing is sent until you unlock it. The Telegram page says so. Your phone cannot know it.

While CuliBox runs, the store closing by itself after its time does not stop Telegram.

## Two CuliBoxes need two bots

Telegram gives the messages of a bot to one program only. If two CuliBoxes, or CuliBox and another program, use the same bot, answers get lost. Make one bot for each. You can connect all of them to the same Telegram account.

## Remove it

1. Press **Disconnect** on the Telegram page.
2. In Telegram, send `/revoke` to @BotFather, so that the old token stops working. `/deletebot` removes the whole bot.
3. Delete the chat with the bot, if you want the old messages gone.

Do this too before you remove CuliBox from the machine.

## If something is wrong

| You see | Do this |
|---|---|
| Nothing comes | Look at the Telegram page: is the project at **Name only** or higher? Is it paused, or is the store locked? Is CuliBox still open and in use on another device? Send a test message. |
| "Another program uses this bot" | Something else reads this bot. Give CuliBox a bot of its own. |
| "The service cannot be reached" | The machine cannot reach `api.telegram.org`. CuliBox keeps trying. |
| "The token was refused" | The token was revoked or the bot was deleted. Press **Disconnect**, then connect with a new token. |
| **Open CuliBox** does not open | The phone cannot reach the address on the Telegram page. See [Remote access](REMOTE-ACCESS.md). |
| You think somebody has the token | Send `/revoke` to @BotFather, press **Disconnect**, and connect with the new token. |

## What CuliBox keeps

- **The token** is in the encrypted store, under the id `channel-telegram`.
- **The rest** is in `channels.db` in the data folder: who is connected, the levels, and for each message the project, the session's name, the time and a fingerprint of the text. It never holds the text itself. Rows about messages go after 30 days.
- **The audit log** has a row for each connect, pause, change of a level, message sent, and answer taken or refused, never with the text. Messages from strangers are only counted; they get no reply.
