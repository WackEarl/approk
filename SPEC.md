# approk – Spezifikation

**Aktionsdienst für Bots mit Freigabe durch Menschen**

| | |
|---|---|
| Version | Entwurf 0.1 (08.12.2026) |
| Auftraggeber | Owner |
| Entwurf | Assistent |
| Review und Repo | Entwickler (`WackEarl/approk`, `SPEC.md` im Repo-Root) |
| Lizenz | MIT |
| Sprache | Go, ein statisches Binary, Container-Image |

Kennzeichnung im Text: **Vorschlag** = aus dem Entwurf, Owner und Entwickler dürfen begründet widersprechen. **Offen** = nicht entschieden. **Entschieden (08.12.2026)** = im Review geklärt und vom Owner freigegeben. Alles ohne Kennzeichnung ist vom Owner entschieden. Spätere Entscheidungen ersetzen frühere.

---

## 1. Ziel und Abgrenzung

approk ist ein eigenständiger Dienst, der **Aktionen** ausführt, die Bots (oder Skripte) anfordern, und der riskante Aktionen erst nach **Freigabe durch einen Menschen** laufen lässt. Er ist als öffentliches Projekt für beliebige Setups nutzbar. Das Setup (Hosts, Pfade, Proxy) ist reine Konfiguration, nichts davon ist im Code festgelegt.

Ziele und Funktionen von approk:

- Bots reichen Aktionen selbst ein, über MCP oder REST: als einmaliges Ad-hoc-Skript oder zum Speichern als feste Aktion („Aktion speichern“, Abschnitt 3.1). Kein Ablegen von Dateien, kein Config-Eingriff.
- Eine Aktion besteht aus wenigen kurzen Teilen (Obergrenze konfigurierbar, `parts.max_count`). Jeder Teil hat einen Test, und Revert oder Backup, wo die Kategorie das verlangt.
- Freigabe einmal pro Aktion, mit vollständiger Codevorschau am Handy, Ablehnen-Button und Bindung an exakt den eingereichten Code.
- Probelauf (Dry-Run) als eigener Modus, Sperren pro Ziel, Zeitlimits, Ratenlimit.
- Eigener Login (Passwort, optional TOTP) und API-Token pro Client mit eigenen Rechten. Kein Authelia-Zwang.
- Durchsuchbares Audit und Archiv in SQLite, überlebt Neustarts.
- Direkt als MCP-Server und als REST-API nutzbar.

Alternativen (Recherche 08.12.2026) und warum sie nicht reichen:

| Tool | Lücke gegenüber approk |
|---|---|
| opsgate | festes Aktions-Set für Kubernetes, keine frei definierbaren Aktionen |
| GateMCP, toolstile, PrivacyFence | halten fremde MCP-Aufrufe an, führen selbst nichts aus |
| Rundeck, Semaphore, Windmill, Dagu, n8n, StackStorm | große Plattformen, Freigabe nur teilweise oder nur für ihre eigenen Agents |

Nicht-Ziele: kein Workflow-System mit Verzweigungen und Schleifen, kein Ersatz für Ansible oder Terraform, kein Secret-Manager.

## 2. Begriffe

| Begriff | Bedeutung |
|---|---|
| **Aktion** | Eine benannte Folge von 1 bis `parts.max_count` Teilen. Entweder fest (YAML) oder ad-hoc (eingereicht). |
| **Teil** | Ein Schritt mit einem weit gefassten Zweck: eigener Prozess, eigener Test, eigene Kategorie. |
| **Kategorie** | `reversible`, `irreversible` oder `safe` (Abschnitt 8), pro Teil. |
| **Lauf** (Run) | Eine Ausführung einer Aktion mit Parametern, durch einen Client angefordert. |
| **Freigabe** (Approval) | Entscheidung eines Menschen über genau einen Lauf: freigeben oder ablehnen. |
| **Gespeicherte Aktion** | Feste Aktion, die ein Client einreicht und ein Mensch per Speicher-Freigabe freigibt (3.1). |
| **Speicher-Freigabe** | Prüfung einer eingereichten Aktionsdefinition durch einen Menschen, bevor sie als feste Aktion gespeichert wird. Kein Lauf. |
| **Client** | Ein Bot, Skript oder Dienst mit API-Token und eigenen Rechten. |
| **Benutzer** | Ein Mensch mit Login in der Web-UI. Nur Benutzer können freigeben. |
| **Executor** | Plugin, das Code eines Teils auf einem Ziel ausführt (lokal, SSH, später Docker, HTTP). |
| **Ziel** (Target) | Ein benannter Bezug auf etwas Veränderbares (Container, Datei, Host), für die Sperre. |
| **Arbeitsordner** | Ordner pro Lauf, über den Teile Werte weitergeben. |
| **Dry-Run** | Probelauf: Teile zeigen ihren Plan und ändern nichts. |

## 3. Betriebsarten

Zwei Betriebsarten, ein Kern. Intern ist beides dasselbe Objekt: eine Aktion aus höchstens `parts.max_count` Teilen.

| | Feste Aktion | Ad-hoc-Skript |
|---|---|---|
| Definition | YAML-Datei im Aktionsverzeichnis, vom Admin gepflegt | JSON, vom Client per MCP oder REST eingereicht |
| Parameter | typisiert und validiert | optional, gleiche Typen |
| MCP | als eigenes Tool angeboten (Abschnitt 13) | über das Tool `approk_submit_script` |
| Freigabe | pro Aktion konfigurierbar | **immer** |
| Lebensdauer | bleibt, jeder Aufruf ist ein Lauf | einmalig, nach dem Lauf archiviert |
| Sichtbar für den Owner | in der Aktionsliste | im Freigabe-Eingang, ohne Config-Eingriff |
| Herkunft | YAML-Datei vom Admin oder gespeicherte Aktion eines Clients (3.1) | einmalig eingereicht |

Ad-hoc-Skripte dürfen nur auf Executor-Aliasen laufen, die der Admin dafür freigegeben hat (`allow_adhoc: true`, Abschnitt 14).

### 3.1 Aktion speichern

**Entschieden (08.12.2026):** Ein Client mit dem Recht `submit_action` kann eine Aktionsdefinition einreichen, damit sie nach Prüfung durch einen Menschen als feste Aktion gespeichert wird. Das Format ist dasselbe wie bei festen YAML-Aktionen (Abschnitt 5), einschließlich Teile, Kategorien, Parameter, `files:` und Freigabemodus (`approval`). Vom Admin gepflegte YAML-Aktionen funktionieren unverändert weiter.

Ablauf:

1. Der Client reicht die Definition per MCP (`approk_submit_action`) oder REST (`POST /action-submissions`) ein.
2. Der Dienst validiert sie wie eine YAML-Aktion (Abschnitt 11.3), einschließlich der Bedingung für `approval: none` (4.1). Ist die `id` bereits eine vom Admin gepflegte YAML-Aktion, wird die Einreichung abgelehnt. Ausgeführt wird dabei nichts, auch kein Dry-Run. `allow_adhoc` gilt nur für Ad-hoc-Skripte, nicht für Speicher-Einreichungen; die Kontrolle ist die Speicher-Freigabe.
3. Es entsteht eine **Speicher-Freigabe** in `pending` mit Frist `approvals.ttl`. Sie ist kein Lauf. Im Freigabe-Eingang ist sie als „Speicher-Freigabe“ gekennzeichnet.
4. Der Mensch sieht die eingereichte Definition vollständig: Code aller Teile mit `precheck`, `test`, `revert` und `backup`, `files:`, Parameterdefinitionen, Kategorien und Freigabemodus, **nie gekürzt**. Gibt es schon eine aktive Version derselben `id`, zeigt die Ansicht zusätzlich die Unterschiede zu dieser Version (**Vorschlag**). Die Definition wird in dieser Ansicht nicht bearbeitet; wer etwas ändern will, lehnt ab, und der Client reicht neu ein.
5. **Freigeben:** Die eingereichte Definition wird unverändert als neue Version gespeichert und ist ab dann die aktive feste Aktion. Sie ist an ihren `code_hash` gebunden; `version` (Hash über die kanonisierte Definition, 4.1) hält zusätzlich Kategorien, Parameter und Freigabemodus fest. Vor jedem Lauf einer gespeicherten Aktion prüft der Dienst beide Werte gegen die gespeicherte aktive Version. Weicht etwas ab, startet der Lauf nicht, und es gibt einen Audit-Eintrag.
6. **Ablehnen** oder Fristablauf: Die Einreichung endet in `denied` bzw. `expired`. Eine bereits aktive Version bleibt aktiv.

**Änderungen:** Eine neue Einreichung mit derselben `id` ist eine neue Version und braucht eine eigene, vollständige Speicher-Freigabe. Bis diese freigegeben ist, bleibt die bisherige aktive Version aktiv; das gilt auch, wenn die neue Version abgelehnt wird oder abläuft. Pro `id` gibt es höchstens eine offene Speicher-Freigabe: Eine identische offene Einreichung liefert die bestehende zurück (Dedup), eine weitere mit anderer Definition wird abgelehnt, bis die offene entschieden ist.

**Speicherort:** Gespeicherte Aktionen und alle ihre Versionen liegen in **SQLite**, nicht im Aktionsverzeichnis. Das Aktionsverzeichnis bleibt den vom Admin gepflegten YAML-Dateien vorbehalten. So gibt es pro Aktion nur eine Quelle, und weder der Dateiwächter noch eine Änderung auf der Platte kann eine ungeprüfte Version aktivieren. Für die Sicherung reicht damit das Datenverzeichnis (14.2).

**Eindeutige IDs:** Eine `id` gehört entweder zu einer YAML-Aktion oder zu einer gespeicherten Aktion. Legt der Admin später eine YAML-Datei mit der `id` einer gespeicherten Aktion an, wird diese Datei als fehlerhaft deaktiviert und steht in der Validierungsliste; die gespeicherte Aktion bleibt aktiv.

**Liste, Deaktivieren, Löschen:**
- Die Aktionsliste in der UI und `GET /actions` zeigen feste Aktionen beider Quellen, mit Quelle (`yaml` oder `saved`), aktiver Versionsnummer, Freigabemodus und einem Hinweis auf eine offene Speicher-Freigabe. Gelöschte gespeicherte Aktionen erscheinen dort nicht.
- Deaktivieren und wieder Aktivieren einer gespeicherten Aktion macht ein Mensch in der UI (Rolle `approver` oder `admin`). Eine deaktivierte Aktion ist nicht startbar. Neue Versionen ändern den Zustand `disabled` nicht. YAML-Aktionen werden weiter über die Datei gesperrt (`approval: disabled`).
- Löschen nur durch einen Menschen in der UI (Rolle `approver` oder `admin`). Clients haben dafür keinen Endpunkt. Das Löschen ist ein Soft Delete: Die Aktion verschwindet aus der Liste und ist nicht startbar, Versionen und Audit bleiben erhalten. Wird dieselbe `id` später wieder eingereicht, braucht sie eine neue Speicher-Freigabe.

**Zustände:**

| Objekt | Zustände |
|---|---|
| Gespeicherte Aktion | `active`, `disabled`, `deleted` |
| Version einer gespeicherten Aktion | `pending`, `active`, `superseded` (frühere aktive Version), `denied`, `expired` |

**Audit:** Einreichung, Speicher-Freigabe freigegeben, abgelehnt oder abgelaufen, gespeicherte Aktion deaktiviert, aktiviert oder gelöscht, Hash-Abweichung vor einem Lauf. Jeweils mit Client bzw. Benutzer, Aktions-ID, Versionsnummer und `code_hash`.

### 3.2 Ansicht (nur lesen, Stufe 1b)

Ein Client mit dem Recht `share_document` reicht ein Dokument zur Ansicht ein: Markdown (sicher gerendert), Klartext oder ein Bild. Nichts daran ist ausführbar, es gibt keine Freigabe und keinen Lauf.

- Einreichen per MCP (`approk_share_document`) oder REST (`POST /documents`) mit Titel, Format und Inhalt. Antwort mit `document_id` und `view_url`. Größenlimit konfigurierbar (**Vorschlag** 1 MiB pro Dokument), größere Dokumente werden abgelehnt.
- Jedes Dokument hat eine eigene URL in der UI, sichtbar nur für angemeldete Benutzer. Die UI listet die Dokumente mit Titel, einreichendem Client und Zeit.
- Speicherung: Metadaten in SQLite, Inhalt im Archivverzeichnis. Aufbewahrung konfigurierbar (**Vorschlag** 180 Tage, wie das Lauf-Archiv).
- Markdown-Rendering bereinigt HTML: keine Skripte, keine Event-Handler, keine `javascript:`- oder `data:`-Links. Bilder nur, wenn sie mit dem Dokument mitgeliefert sind; externe Bild-URLs werden nicht geladen (**Vorschlag**). Die Seite läuft unter der strikten Content-Security-Policy (Abschnitt 16).
- Audit: Dokument eingereicht, mit Client, `document_id`, Format und Größe.

## 4. Datenmodell

Alle Zeiten UTC in der Datenbank, Anzeige in der Zeitzone des Benutzers. IDs sind ULIDs (Vorschlag).

### 4.1 Aktion (`Action`)

| Feld | Typ | Beschreibung |
|---|---|---|
| `id` | string | Slug `[a-z0-9-]+`, eindeutig. Ad-hoc: `adhoc-<ULID>` |
| `title`, `description` | string | Anzeige und MCP-Beschreibung |
| `group` | string | optional, für Rechte und UI |
| `kind` | enum | `fixed` oder `adhoc` |
| `source` | enum | nur bei `fixed`: `yaml` (vom Admin gepflegt) oder `saved` (per Speicher-Freigabe, 3.1) |
| `approval` | enum | `required` (Standard), `none`, `disabled` (gesperrt). Ad-hoc immer `required`. **Entschieden (08.12.2026):** Bei festen Aktionen (YAML und gespeichert) ist `none` für alle Kategorien erlaubt (`safe`, `reversible`, `irreversible`), wenn jeder Parameter eingeschränkt ist (4.6). Sonst lehnt die Validierung die Aktion ab. |
| `params[]` | Liste | Parameterdefinitionen (4.6) |
| `parts[]` | 1 bis `parts.max_count` | Teile (4.2) |
| `rate_limit`, `cooldown` | | pro Aktion (Abschnitt 9.4) |
| `mcp.expose` | bool | als eigenes MCP-Tool anbieten (Standard `true`) |
| `env` | Objekt | feste Konfigurationswerte der Aktion, als gleichnamige Umgebungsvariable an jeden Teil übergeben (keine Secrets; Secrets siehe 11.5) |
| `version` | string | Hash über die kanonisierte Definition, geht in die Freigabe-Bindung ein |
| `version_no` | int | nur bei gespeicherten Aktionen: laufende Nummer der Version (3.1) |

### 4.2 Teil (`Part`)

| Feld | Beschreibung |
|---|---|
| `id`, `title`, `purpose` | Überschrift und weit gefasster Zweck, ein Satz |
| `category` | `reversible`, `irreversible`, `safe` |
| `executor` | Name eines konfigurierten Executor-Alias |
| `language` | `bash`, `sh`, `python` (**Vorschlag**, erweiterbar) |
| `code` | Skript des Teils. Länge in Zeichen begrenzt (Abschnitt 6.3) |
| `targets[]` | Sperrschlüssel, z. B. `container:<NAME>`. `${…}` mit Parameter- und `env`-Werten wird vor der Sperre aufgelöst (nur hier, nie im Code) |
| `inputs[]`, `outputs[]` | deklarierte Werte aus bzw. für andere Teile (Abschnitt 6.4) |
| `precheck` | optional: Skript, Exit 0 = Ziel schon erreicht, Teil wird übersprungen |
| `test` | Skript plus `retries`, `interval`, `timeout`. Pflicht bei `reversible` und `irreversible`, bei `safe` optional |
| `revert` | `run` plus `test`. Pflicht bei `reversible`, sonst verboten |
| `backup` | `run` plus `test`. Optional bei `irreversible`, sonst verboten |
| `timeout` | Zeitlimit für `code` (Standard und Maximum in der Server-Konfiguration) |
| `dry_run` | `true` (Standard): der Teil wird im Dry-Run-Modus mit `APPROK_DRY_RUN=1` ausgeführt und soll nur seinen Plan ausgeben. `false`: der Teil wird im Dry-Run nicht ausgeführt, nur im Plan erwähnt |

`revert` und `backup` zählen nicht gegen die Obergrenze `parts.max_count`, laufen aber genauso (Executor, Zeitlimit, Log) und werden genauso geprüft (eigener `test`). Für ihre Länge gilt dieselbe Zeichengrenze wie für Teile (**Vorschlag**).

### 4.3 Lauf (`Run`)

`id`, `action_id`, `action_version`, `client_id` (Anforderer), `params` (Secret-Parameter maskiert), `reason`, `ticket` (optional, Freitext oder URL), `state` (Abschnitt 7), `dry_run_result`, `approval_id`, `code_hash` (unveränderlich ab Einreichung), `binding_hash` (beim Freigeben gebildet, 4.7), `backup_enabled` (Entscheidung bei der Freigabe), `created_at`, `started_at`, `finished_at`, `workdir`, `archive_path`.

Pro Lauf und Teil (`RunPart`): `part_id`, `state` (`pending`, `skipped`, `backup`, `running`, `testing`, `ok`, `failed`, `timeout`, `reverting`, `reverted`, `revert_failed`, `not_reverted`), `exit_code`, `test_passed`, `test_attempts`, `reverted` (ja/nein), `started_at`, `finished_at`, `log_path`.

### 4.4 Freigabe (`Approval`)

`id`, `run_id`, `state` (`pending`, `approved`, `denied`, `expired`), `binding_hash` (beim Freigeben gebildet, 4.7), `confirmed_categories` (pro Teil, vom Menschen bestätigt oder geändert), `backup_enabled`, `double_confirmed_at` (nur bei `irreversible`), `decided_by` (Benutzer), `decided_at`, `deny_reason`, `expires_at`.

### 4.5 Client und Benutzer

**Client:** `id`, `name`, `token_hash`, `token_prefix` (zur Anzeige), `permissions` (Abschnitt 9.4), `callback_url`, `callback_secret` (verschlüsselt), `created_at`, `last_used_at`, `revoked_at`.

**Benutzer:** `id`, `username`, `password_hash`, `totp_secret` (verschlüsselt, optional), `role` (`admin`, `approver`, `viewer`; **Vorschlag**), `disabled`, `created_at`.

### 4.6 Parameter

Typen: `string` (`pattern`, `min_len`, `max_len`), `int` und `number` (`min`, `max`), `bool`, `choice` (feste Werteliste). Jeder Parameter hat `name` (`[a-z][a-z0-9_]*`), `description`, `required`, `default`, `secret` (bei `true` maskiert in Logs, Audit und Freigabeansicht). Validierung passiert serverseitig vor dem Anlegen des Laufs.

**Eingeschränkte Parameter bei `approval: none`** (**Entschieden (08.12.2026)**): Jeder Parameter muss auf eine feste Wertemenge beschränkt sein, damit ein Client ohne Freigabe keinen freien Text übergeben kann:
- `choice`: feste Werteliste.
- `bool`: zwei Werte.
- `string`: nur mit `pattern`. Das Muster muss mit `^` beginnen und mit `$` enden und darf nicht beliebigen Text zulassen (`^.*$`, `^.+$`, `^[\s\S]*$` werden abgelehnt).
- `int` und `number`: nur mit `min` **und** `max` (begrenzter Wertebereich, **Vorschlag**).
- Ein optionaler Parameter ohne `default` lässt den Wert „nicht angegeben“ zu; das gilt als zusätzlicher fester Wert.
- Eine Aktion ohne Parameter erfüllt die Bedingung.

Sonst lehnt die Validierung `approval: none` ab, beim Laden einer YAML-Aktion und beim Einreichen einer gespeicherten Aktion.

**Parameter werden nie in Code eingesetzt.** Sie erreichen den Teil ausschließlich als Umgebungsvariable `APPROK_PARAM_<NAME>` (Großbuchstaben). So gibt es kein Zusammenbauen von Shell-Strings, und ein freigegebener Code bleibt Byte für Byte derselbe.

### 4.7 Freigabe-Bindung

**Entschieden (08.12.2026):** Es gibt zwei Hashes.

- `code_hash` = SHA-256 über die kanonisierte Form des eingereichten Codes aller Teile (Code, `precheck`, `test`, `revert`, `backup`, dazu `files:` aus 6.3). Er ist ab dem Anlegen des Laufs unveränderlich.
- `binding_hash` = SHA-256 über `code_hash`, Aktions-ID, Executor, Targets und Zeitlimits der Teile, die Parameterwerte, die **bestätigten Kategorien**, die **Backup-Auswahl** und die `dry_run`-Einstellung. Er wird **beim Freigeben** gebildet, weil der Mensch in der Freigabe Kategorien ändern und das Backup abwählen darf.

Der Server führt ausschließlich den Code aus, den er beim Anlegen des Laufs in den Archivordner kopiert hat. Vor jedem Teil prüft er `code_hash` gegen die Archivkopie und `binding_hash` gegen die freigegebenen Entscheidungen. Ändert sich etwas, ist die Freigabe ungültig und der Lauf endet, ohne den Teil zu starten.

## 5. Aktions-YAML

Dateien liegen im Aktionsverzeichnis (Abschnitt 14), eine Aktion pro Datei, auch in Unterordnern. Beispiel einer festen Aktion mit zwei Teilen:

```yaml
id: log-level-setzen
title: Log-Level eines Dienstes setzen und Dienst neu starten
description: Setzt log_level in der Konfigurationsdatei und startet den Container neu.
group: wartung
approval: required
rate_limit: { max: 6, per: 1h }
cooldown: 2m
mcp: { expose: true }

params:
  - name: container
    type: string
    pattern: '^[a-z0-9][a-z0-9_.-]{0,62}$'
    description: Containername
    required: true
  - name: log_level
    type: choice
    values: [debug, info, warn, error]
    required: true

env:                                  # fester Konfigurationswert, kein Secret
  CONFIG_FILE: "<PFAD_ZUR_KONFIGDATEI>"

parts:
  - id: wert-setzen
    title: Konfigurationswert merken und setzen
    purpose: log_level in der Konfigurationsdatei ändern
    category: reversible
    executor: host-ssh
    language: bash
    targets: ["file:${CONFIG_FILE}"]
    outputs: [old_log_level]
    timeout: 30s
    code: |
      # --- Alten Wert merken ---
      grep -m1 '^log_level=' "$CONFIG_FILE" | cut -d= -f2 > "$APPROK_OUT/old_log_level"
      # --- Neuen Wert setzen ---
      sed -i "s/^log_level=.*/log_level=${APPROK_PARAM_LOG_LEVEL}/" "$CONFIG_FILE"
    precheck: |
      grep -qx "log_level=${APPROK_PARAM_LOG_LEVEL}" "$CONFIG_FILE"
    test:
      run: |
        grep -qx "log_level=${APPROK_PARAM_LOG_LEVEL}" "$CONFIG_FILE"
      retries: 1
      interval: 1s
      timeout: 10s
    revert:
      run: |
        sed -i "s/^log_level=.*/log_level=$(cat "$APPROK_IN_OLD_LOG_LEVEL")/" "$CONFIG_FILE"
      test:
        run: |
          grep -qx "log_level=$(cat "$APPROK_IN_OLD_LOG_LEVEL")" "$CONFIG_FILE"
        retries: 1
        interval: 1s
        timeout: 10s

  - id: neu-starten
    title: Container neu starten und Gesundheit abwarten
    purpose: Dienst mit neuer Konfiguration starten
    category: safe
    executor: host-ssh
    language: bash
    targets: ["container:${container}"]
    timeout: 60s
    code: |
      docker restart "$APPROK_PARAM_CONTAINER"
    test:                              # bei safe optional
      run: |
        [ "$(docker inspect -f '{{.State.Health.Status}}' "$APPROK_PARAM_CONTAINER")" = healthy ]
      retries: 12
      interval: 5s
      timeout: 90s
```

Die Zeichenketten `<…>` sind Platzhalter. Schlägt Teil 2 fehl, wird er selbst nicht zurückgedreht, weil er `safe` ist und nichts zurückgedreht werden muss. Er blockiert den Rückweg aber auch nicht, weil er nicht `irreversible` ist. Deshalb läuft danach der Revert von Teil 1 (Konfigurationswert zurück).

Validierung beim Laden (Abschnitt 11.3) prüft unter anderem: 1 bis `parts.max_count` Teile, Zeichengrenze, bekannte Kategorie und Executor, Test und Revert, wo die Kategorie sie verlangt, Parameterdefinitionen, `inputs` eines Teils verweisen nur auf `outputs` **früherer** Teile, nie auf eigene (ein Teil listet seinen eigenen Output nicht in `inputs`; `revert` und `backup` erhalten die eigenen `outputs` automatisch, 6.4). In `targets` steht `${name}` für einen Parameter- oder `env`-Wert, nicht `APPROK_PARAM_<NAME>`; Syntax-Check der Skripte.

## 6. Teile, Code und Arbeitsordner

### 6.1 Regeln für Code

- Höchstens `parts.max_count` Teile pro Aktion (Server-Konfiguration, Standard 5). Mehr lehnt der Dienst beim Laden bzw. Einreichen ab. Kurze Teile bleiben das Ziel, damit jeder Teil einzeln prüfbar und testbar ist.
- Ein Teil hat einen Zweck, der weit gefasst sein darf. Jeder Teil funktioniert für sich.
- Kommentare nur minimal, der Code erklärt sich selbst. Jeder Block bekommt eine kurze Überschrift (`# --- Überschrift ---`). **Entschieden (08.12.2026):** wird nicht erzwungen, nur Hinweis in der Validierung.
- Einheitlicher Code, gelintet, soweit es einfach geht (6.5).

### 6.2 Jeder Teil ein Prozess

Jeder Teil (und jedes `precheck`, `test`, `revert`, `backup`) läuft als **eigener Prozess** über den Executor. Zustand zwischen Teilen geht nur über den Arbeitsordner (6.4). Kein gemeinsamer Shell-Zustand, keine festen Temp-Pfade.

### 6.3 Zeichengrenze

Gezählt werden Zeichen (Unicode-Codepoints) des Felds `code` pro Teil. **Entschieden (08.12.2026):** ohne Ausnahme für Kommentare und Heredocs (einfach, nicht zu umgehen). Eine konfigurierbare Grenze in der Server-Konfiguration, `parts.hard_limit_chars` (Ablehnung beim Laden bzw. Einreichen). Zusätzlich gibt es eine weiche Schwelle `parts.soft_limit_chars` mit Warnung (Vorschlag). **Entschieden (08.12.2026):** Startwert weich 6.000, hart 10.000 Zeichen pro Teil. Die Grenze gilt auch für `revert`, `backup`, `test` und `precheck`.

Skripte können größere eingebettete Inhalte wie Templates enthalten. Deshalb darf eine Aktion `files:` mitbringen: Dateien, die nicht als Code zählen, aber in der Freigabeansicht vollständig sichtbar sind (Binärdateien mit Hash und Größe), im `code_hash` enthalten sind und im Arbeitsordner unter `$APPROK_WORKDIR/files/` liegen. **Entschieden (08.12.2026):** `files:` kommt in Stufe 1, schlank, mit Größenlimit (Vorschlag 1 MiB je Datei).

### 6.4 Arbeitsordner und Werte zwischen Teilen

Pro Lauf legt der Dienst auf dem Ziel (über den Executor) einen Arbeitsordner an. Umgebungsvariablen, die jeder Prozess erhält:

| Variable | Inhalt |
|---|---|
| `APPROK_WORKDIR` | Arbeitsordner des Laufs |
| `APPROK_OUT` | `$APPROK_WORKDIR/out`: hier schreibt ein Teil seine deklarierten `outputs` als Dateien `<name>` |
| `APPROK_IN_<NAME>` | Pfad zur Datei mit dem Wert eines deklarierten `inputs` (`teil.name`). Namen von `outputs` sind je Aktion eindeutig, die Validierung lehnt Doppelte ab |
| `APPROK_PARAM_<NAME>` | Parameterwert |
| `APPROK_DRY_RUN` | `1` im Dry-Run, sonst `0` |
| `APPROK_RUN_ID`, `APPROK_PART` | Lauf-ID und Teil-ID |

Der Dienst reicht nur deklarierte Werte weiter (Vorschlag: höchstens 64 KiB je Wert). `revert` und `backup` eines Teils erhalten zusätzlich als `APPROK_IN_<NAME>` alle `outputs` ihres Teils und der früheren Teile. Der Arbeitsordner wird nach dem Lauf gelöscht, außer bei `reverted`, `halted` und `interrupted` (dort nach 7 Tagen, konfigurierbar, damit man nachsehen kann; **Entschieden (08.12.2026)**).

### 6.5 Lint

Beim Laden bzw. Einreichen: Syntax-Check (`bash -n`, `sh -n`, `python -m py_compile`). Zusätzlich `shellcheck` und `ruff`, wenn im Image vorhanden. Ergebnis **Vorschlag**: Syntaxfehler = Ablehnung, Lint-Funde = Warnung in der Validierung und in der Freigabeansicht. **Entschieden (08.12.2026):** Lint-Funde blockieren nie, sie bleiben Warnung.

## 7. Lebenszyklus eines Laufs

```mermaid
stateDiagram-v2
    [*] --> submitted: Client fordert an
    submitted --> invalid: Validierung fehlgeschlagen
    submitted --> dry_run: Probelauf nötig
    submitted --> pending_approval: kein Probelauf
    dry_run --> pending_approval: Plan liegt vor
    dry_run --> queued: approval = none, Plan liegt vor
    submitted --> queued: approval = none
    pending_approval --> denied: abgelehnt
    pending_approval --> expired: Frist abgelaufen
    pending_approval --> queued: freigegeben
    queued --> running: Sperren erhalten
    queued --> queued_timeout: Sperre nicht rechtzeitig frei
    running --> succeeded: alle Teile ok
    running --> reverting: Teil fehlgeschlagen oder Abbruch
    reverting --> reverted: alles Veränderte zurückgedreht
    reverting --> reverted: nichts Verändertes (nur safe-Teile)
    reverting --> halted: irreversibler Teil oder Revert fehlgeschlagen
    running --> interrupted: Dienst neu gestartet
    succeeded --> [*]
    reverted --> [*]
    halted --> [*]
    denied --> [*]
    expired --> [*]
    invalid --> [*]
    queued_timeout --> [*]
    interrupted --> [*]
```

Scheitert der Dry-Run, geht der Lauf trotzdem weiter zur Freigabe bzw. in die Warteschlange, der Fehler steht im Plan der Freigabeansicht (Vorschlag).

Endzustände: `succeeded`, `reverted` (Lauf fehlgeschlagen, alles zurückgedreht), `halted` (Lauf fehlgeschlagen, Rückweg gestoppt, Mensch muss eingreifen), `denied`, `expired`, `invalid`, `queued_timeout` (Sperre nicht rechtzeitig frei), `interrupted`.

### 7.1 Ablauf eines Teils

1. `precheck` (wenn vorhanden): Exit 0 → Teil `skipped`, der Test läuft trotzdem, der Teil gilt als nicht verändert und wird nie zurückgedreht. **Entschieden (08.12.2026):** Scheitert der Test nach einem übersprungenen Teil, löst das **keinen** Revert dieses Teils aus. Der Lauf endet als `halted` mit Hinweis, dass der Precheck das Ziel als erreicht gemeldet hat, der Test das aber nicht bestätigt.
2. `backup` (nur `irreversible`, nur wenn `backup_enabled`): muss **vor der ersten Änderung** des Teils laufen und seinen Test bestehen. Schlägt es fehl, startet der Teil nicht.
3. `code` mit Zeitlimit.
4. `test`: bis zu `retries` Versuche im Abstand `interval`, höchstens `timeout` insgesamt. Der Test prüft gezielt die Wirkung des Teils, nicht nur den Exit-Code des Codes. Exit 0 = bestanden. `safe` ohne Test: der Exit-Code von `code` ist das Ergebnis.
5. Besteht der Test, folgt der nächste Teil. Sonst gilt der Teil als `failed` und **blockiert alle Folgeteile**.

### 7.2 Revert nach Fehler oder Abbruch

- Der Revert läuft **rückwärts**. Ist der fehlgeschlagene Teil `reversible`, läuft zuerst sein eigener Revert (er kann halb fertig sein, sein Revert muss auch diesen Zustand aufräumen). Danach folgen die erledigten Teile davor.
- Übersprungene und `safe`-Teile werden nicht zurückgedreht und halten den Rückweg nicht auf.
- Jeder Revert hat einen eigenen Test. Besteht er nicht, stoppt der Lauf als `halted` mit Meldung.
- Trifft der Rückweg auf einen `irreversible`-Teil (den fehlgeschlagenen oder einen erledigten davor), **stoppt der Lauf** (`halted`). Die Meldung nennt genau, was zurückgedreht wurde, was nicht, und (falls ein Backup lief) wo es liegt. Teile vor dem irreversiblen Teil werden nicht automatisch zurückgedreht. **Entschieden (08.12.2026):** Der Button „Restlichen Revert starten“ kommt erst in Stufe 2. In Stufe 1 reicht die genaue Meldung; wer zurückdrehen will, reicht das als neues Ad-hoc-Skript mit Freigabe ein.
- Abbrechen durch einen Benutzer oder berechtigten Client: der laufende Prozess bekommt SIGTERM, nach 10 s SIGKILL, danach wie ein Fehler behandelt (**Entschieden (08.12.2026)**). Bei SSH wird die **ganze Prozessgruppe auf dem Ziel** beendet, nicht nur der lokale SSH-Client. Ein Lauf, der in `queued` auf eine Sperre wartet, ist ebenfalls abbrechbar.
- Nach Neustart des Dienstes werden Läufe in `running` oder `reverting` als `interrupted` markiert und nicht automatisch fortgesetzt. Der Mensch sieht den Zustand pro Teil und kann den Revert anstoßen (**Vorschlag**). **Entschieden (08.12.2026):** Der Wrapper auf dem Ziel legt eine PID-Datei im Arbeitsordner ab. Bei `interrupted` prüft approk darüber, ob der Prozess auf dem Ziel noch läuft, und zeigt das in der UI an.

### 7.3 Zeitlimits und Sperren

- Zeitlimit pro Teil (`timeout`), pro Test (`test.timeout`), pro Revert und Backup. Bei Überschreitung: Prozess beenden, Teil gilt als `timeout` (wie `failed`).
- Ein Gesamtlimit pro Lauf (Server-Konfiguration, Vorschlag).
- **Sperre pro Ziel:** Vor dem Start eines Laufs nimmt der Dienst alle `targets` aller Teile exklusiv in sortierter Reihenfolge (verhindert Deadlocks). Sind sie belegt, wartet der Lauf in `queued` bis zu `locks.wait_timeout`, danach `queued_timeout` mit Hinweis, wer die Sperre hält. Sperren liegen in SQLite. Nach einem Neustart werden Sperren von Läufen, die als `interrupted` markiert sind, **nicht** sofort freigegeben, solange über die PID-Datei unklar ist, ob der Prozess auf dem Ziel noch läuft. Die UI zeigt dann eine Warnung, und der Mensch gibt die Sperre frei (**Entschieden (08.12.2026)**).
- Globale Obergrenze paralleler Läufe (Server-Konfiguration).

## 8. Kategorien

Der Bot **schlägt** die Kategorie pro Teil vor, der Mensch **bestätigt** sie in der Freigabe und darf sie ändern. Ändert er sie so, dass Pflichtfelder fehlen (z. B. `reversible` ohne `revert`), kann er nicht freigeben. **Entschieden (08.12.2026):** Eine Änderung nach unten (z. B. `reversible` zu `safe`) entfernt den Revert aus dem Ablauf. Die Freigabeansicht zeigt dazu einen Hinweis, und die Änderung steht im Audit.

| | `reversible` | `irreversible` | `safe` |
|---|---|---|---|
| Bedeutung | lässt sich über ein angehängtes Revert-Skript rückgängig machen | geht nicht oder nur sehr schwer rückgängig | ändert nichts, das zurückgeändert werden müsste |
| `revert` | Pflicht, mit eigenem Test | verboten | nicht nötig |
| `backup` | nicht vorgesehen | optional, beim Freigeben abwählbar, mit eigenem Test | nicht nötig |
| `test` | Pflicht | Pflicht | optional, `safe` ist selbst der Test |
| Freigabe | einmal | einmal **plus doppelte Bestätigung durch einen Menschen** | einmal (bei `approval: required`) |
| bei `approval: none` | läuft ohne Freigabe | läuft ohne Freigabe und ohne doppelte Bestätigung | läuft ohne Freigabe |

Regeln:

- Die Kategorie einer Aktion ist die strengste ihrer Teile (`irreversible` > `reversible` > `safe`). Sie steht in der Freigabeansicht, in der Audit-Zeile und im Callback.
- Eine Aktion mit `irreversible`-Teil wird **immer auch ohne Backup angeboten**: das Backup ist ein Angebot, kein Zwang. Die Wahl trifft der Mensch in der Freigabe, Standard ist „Backup an“ (Vorschlag).
- Die doppelte Bestätigung gibt es nur, wenn mindestens ein Teil `irreversible` ist. Sie kommt von einem Menschen (zweiter Schritt in der UI, Vorschlag: ausdrückliche Bestätigung mit Text „Nicht rückgängig zu machen“). Ein Client kann nie bestätigen.
- **Entschieden (08.12.2026):** Bei `approval: none` gibt es keine Freigabe und damit auch keine doppelte Bestätigung. Teile jeder Kategorie, auch `irreversible`, laufen dann ohne Bestätigung durch einen Menschen. Das ist die ausdrückliche Entscheidung des Owners für diese Aktion. Bei gespeicherten Aktionen prüft der Mensch die Definition einmal in der Speicher-Freigabe (3.1). Die UI kennzeichnet solche Aktionen deutlich: Hinweis „ohne Freigabe“, bei `irreversible`-Teilen zusätzlich „irreversibel, läuft ohne Bestätigung“. Bei `approval: none` gibt es beim Lauf keine Backup-Auswahl durch einen Menschen: Ein definiertes `backup` läuft (Vorschlag).
- Im ersten Wurf gibt es **keine Verbotsliste** für `safe`. Der Dienst prüft nicht, ob ein `safe`-Teil wirklich nichts ändert. **Entschieden (08.12.2026):** Die Freigabeansicht zeigt bei `safe`-Teilen einen Hinweis, wenn der Code auffällige Muster enthält (z. B. `rm`, `>`-Umleitung, `mv`, `dd`, `sed -i`, `docker rm`). Die Musterliste ist kurz und konfigurierbar. Der Hinweis blockiert nichts.

## 9. Freigabe, Auth und Rechte

### 9.1 Freigabeablauf

1. Client fordert eine Aktion an (`approk_run_action`, `approk_submit_script` oder REST). Der Dienst validiert, legt den Lauf an und (falls nötig) startet den Dry-Run (9.2).
2. Bei `approval: required` entsteht eine Freigabe in `pending` mit Frist (`approvals.ttl`, Standard 24 h). Die Antwort an den Client enthält `run_id`, `state` und `approval_url`. Der Client wartet nicht blockierend, er fragt den Status ab oder bekommt den Callback.
3. Der Mensch öffnet die **Freigabeansicht** (Abschnitt 12), sieht alles in einer Ansicht und entscheidet:
   - **Freigeben:** mit bestätigten Kategorien, Backup-Auswahl und (bei `irreversible`) doppelter Bestätigung.
   - **Ablehnen:** Button, optionaler Grund. Der Lauf endet in `denied`, der Client erfährt den Grund.
4. Freigabe und Lauf sind an `binding_hash` gebunden (4.7). Bei Frist-Ablauf: `expired`.
5. Eine neue Anforderung derselben Aktion mit gleichen Parametern ersetzt keine laufende Freigabe automatisch. **Entschieden (08.12.2026):** Dedup. Ist dieselbe Aktion vom selben Client mit denselben Parametern und demselben Code schon `pending`, gibt der Server den bestehenden Lauf zurück. Kein `superseded`. Freigabe-Frist `approvals.ttl`: Standard 24 h.
6. **Nur ein Benutzer mit Rolle `approver` oder `admin` kann freigeben.** Tokens haben dieses Recht nicht und können es nicht bekommen (harte Regel im Code). Freigeben erfolgt ausschließlich über die Web-UI-Sitzung.

### 9.2 Dry-Run

Dry-Run ist ein eigener Modus: jeder Teil mit `dry_run: true` läuft mit `APPROK_DRY_RUN=1` und gibt seinen Plan aus, ändert aber nichts. Das Ergebnis erscheint in der Freigabeansicht. Er läuft **vor der Freigabe** (Entscheidung Owner).

**Risiko:** Beim Dry-Run läuft Code, den noch niemand freigegeben hat, und ein Teil kann `APPROK_DRY_RUN` ignorieren. **Entschieden (08.12.2026):** Dry-Run vor der Freigabe läuft automatisch nur bei festen, vom Admin gepflegten Aktionen. Bei Ad-hoc-Skripten läuft vor der Freigabe **kein** automatischer Dry-Run, auch nicht mit dem Recht `dry_run_adhoc`. Dort gibt es nur den Button „Probelauf starten“ nach der Sichtung des Codes durch den Menschen. Der Dry-Run nutzt nie Backup, Revert oder Test.

### 9.3 Login und Clients (Stufe 1)

**Benutzer (Web-UI):**
- Lokale Benutzer mit Passwort (argon2id oder bcrypt, Vorschlag argon2id), Sitzung per Cookie (`HttpOnly`, `Secure`, `SameSite=Strict`), CSRF-Schutz.
- **TOTP** als optionaler zweiter Faktor (Bibliothek wie `pquerna/otp`), mit Wiederherstellungscodes (Vorschlag).
- Brute-Force-Schutz: Verzögerung und Sperre nach Fehlversuchen.
- Erster Benutzer wird über CLI oder Umgebungsvariable angelegt (`approk user add`, Vorschlag), kein Standardpasswort.
- Rollen (**Vorschlag**): `admin` (alles, inkl. Benutzer und Clients), `approver` (freigeben, alles lesen), `viewer` (lesen).

**Clients (Bots):**
- API-Token pro Client, hochentropisch, im Format `apk_<prefix>_<secret>` (Vorschlag), **nur gehasht gespeichert** (SHA-256), im Klartext einmalig bei der Erzeugung sichtbar, widerrufbar und rotierbar.
- Übergabe als `Authorization: Bearer <token>` (REST und MCP).
- Jeder Client hat eigene Rechte (9.4) und eine eigene Callback-URL (Abschnitt 15).

**Nicht in Stufe 1:** Passkey (WebAuthn) und OIDC (Stufe 2). Ein Reverse-Proxy oder OIDC davor ist optional und ändert nichts an den eigenen Konten. Kein Authelia-Zwang.

### 9.4 Rechte, Ratenlimit, Abklingzeit

Rechte pro Client:

| Recht | Bedeutung |
|---|---|
| `actions` | Liste von Aktions-IDs oder Gruppen (Muster erlaubt), die der Client aufrufen darf |
| `submit_adhoc` | darf Ad-hoc-Skripte einreichen (nur auf erlaubten Executor-Aliasen) |
| `submit_action` | darf Aktionsdefinitionen zum Speichern als feste Aktion einreichen (3.1) |
| `share_document` | darf Dokumente zur Ansicht einreichen (3.2, Stufe 1b) |
| `dry_run_adhoc` | reserviert; löst bei Ad-hoc-Skripten keinen Dry-Run vor der Freigabe aus (9.2, entschieden 08.12.2026) |
| `read_runs` | eigene Läufe lesen (Standard), `read_all_runs` alle |
| `read_audit` | Audit durchsuchen |
| `cancel` | eigene Läufe abbrechen |

Ratenlimit und Abklingzeit pro Aktion (`rate_limit: {max, per}`, `cooldown`) gelten pro Client und zusätzlich global (Vorschlag). Überschreitung: Anforderung wird abgelehnt (HTTP 429, MCP-Fehler) und im Audit vermerkt. Zusätzlich gibt es ein Limit offener Freigaben pro Client (Vorschlag), gegen Freigabe-Flut; offene Speicher-Freigaben zählen mit.

## 10. Executor-Plugins

Ein Executor führt Code eines Teils auf einem Ziel aus. Die Schnittstelle ist so geschnitten, dass sich neue Executoren ohne Änderung des Kerns ergänzen lassen.

**Stufe 1:** `script` (lokal im Container von approk) und `ssh`. **Stufe 2:** `docker` (Docker-API) und `http`. Der Kern kennt keinen Executor-Typ namentlich, er kennt nur das Interface und die Registrierung.

Interface-Skizze (**Vorschlag**):

```go
package executor

type Executor interface {
    // Type liefert den Typnamen, z. B. "script" oder "ssh".
    Type() string

    // Validate prüft die Konfiguration eines Alias beim Start.
    Validate(cfg Config) error

    // ValidatePart prüft beim Laden, ob der Executor den Teil ausführen kann
    // (Sprache, Pflichtfelder), ohne etwas auszuführen.
    ValidatePart(cfg Config, p PartSpec) error

    // Prepare legt den Arbeitsordner an und liefert ein Handle.
    Prepare(ctx context.Context, cfg Config, run RunInfo) (Session, error)
}

type Session interface {
    // Exec führt ein Skript aus (Teil, precheck, test, revert, backup).
    // Die Ausgabe wird zeilenweise in Log geschrieben.
    Exec(ctx context.Context, req ExecRequest, log io.Writer) (ExecResult, error)

    // Put/Get übertragen deklarierte Werte und Dateien in den bzw. aus dem Arbeitsordner.
    Put(ctx context.Context, name string, data []byte) error
    Get(ctx context.Context, name string) ([]byte, error)

    // Close räumt den Arbeitsordner auf (je nach Konfiguration).
    Close(ctx context.Context) error
}

type ExecRequest struct {
    Mode     Mode              // Run | Test | Revert | Backup | Precheck | DryRun
    Language string
    Code     string
    Env      map[string]string // APPROK_*, Parameter, feste env
    Timeout  time.Duration
}

type ExecResult struct {
    ExitCode int
    TimedOut bool
}

// Registrierung beim Start (Stufe 1: einkompiliert).
func Register(typ string, factory func() Executor)
```

Go-Plugins sind unpraktisch. **Entschieden (08.12.2026):** Stufe 1: Executoren sind einkompiliert (Registry). Externe Executoren später nur bei Bedarf, dann als eigener Prozess über stdio mit JSON, kein gRPC.

### 10.1 `script` (lokal)

Startet die Interpreter im approk-Container (Arbeitsordner unter dem Datenverzeichnis). Gedacht für Tests, Entwicklung und Setups, in denen approk selbst die nötigen Rechte hat.

### 10.2 `ssh`

Verbindet sich per SSH mit einem Ziel. Konfiguration pro Alias: Host, Port, Benutzer, Schlüsseldatei, `known_hosts` (Host-Key-Prüfung Pflicht), Wrapper-Pfad. Empfohlenes Beispiel-Setup: Der Schlüssel ist per `authorized_keys` mit **Forced Command** auf einen Wrapper beschränkt. Der Wrapper prüft den Namen (nur `A-Za-z0-9._-`), verbietet Symlinks, setzt ein Zeitlimit und startet den Interpreter. approk liefert dafür ein Referenz-Wrapper-Skript und eine Anleitung mit. Der Wrapper-Pfad und alle Hostdaten sind Konfiguration.

**Entschieden (08.12.2026):** Der Code kommt per Standardeingabe der SSH-Sitzung zum Host. Protokoll: ein Kopf mit Modus, Lauf-ID, Teil-ID, Sprache, Länge und Env, dann der Code. Der Wrapper prüft Länge und Namen, legt den Code in den Arbeitsordner und startet ihn. Ein gemeinsam sichtbares Verzeichnis wird nicht genutzt, weil es ein zweiter Ablageweg neben der Freigabe wäre (die Datei könnte nach der Freigabe ausgetauscht werden).

### 10.3 `docker` und `http` (Stufe 2)

`docker`: Container starten, stoppen, neu starten, Image und Status über die Docker-API (über einen Socket-Proxy, nicht über den rohen `docker.sock`). `http`: HTTP-Aufruf mit Template-Parametern und Erwartung auf Statuscode oder JSON-Pfad. Beide dienen auch dem Live-Status (Stufe 2).

## 11. Speicherung, Archiv und Audit

### 11.1 SQLite

Alle Freigaben, Läufe, Teilzustände, Clients, Benutzer, das Audit sowie gespeicherte Aktionen mit allen Versionen und Speicher-Freigaben (3.1) liegen in einer SQLite-Datenbank im Datenverzeichnis (WAL-Modus, **Vorschlag**: `modernc.org/sqlite`, damit das Binary ohne CGO statisch bleibt). Nach einem Neustart sind offene Freigaben und Verlauf vollständig da. Schema-Migrationen sind versioniert.

### 11.2 Archiv pro Lauf

Pro Lauf ein Ordner im Archivverzeichnis (**Vorschlag**: Metadaten in SQLite, Code und Logs als Dateien):

```
<ARCHIV>/<JJJJ>/<run_id>/
  run.json               Metadaten, Parameter (maskiert), Zustände, Hash
  run.log                Gesamtsicht über alle Teile, zeitgeordnet
  parts/<nr>-<id>/
    code.<ext>           der ausgeführte, freigegebene Code
    run.log              Ausgabe des Teils
    test.log, revert.log, backup.log
```

Das Archiv enthält: Code, Log pro Teil plus Gesamtsicht, Exit-Codes, Testergebnisse, ob zurückgedreht wurde, Start und Ende. Ad-hoc-Skripte werden nach dem Lauf archiviert, nicht gelöscht. Aufbewahrung: konfigurierbar. **Entschieden (08.12.2026):** Archiv 180 Tage, Audit 1 Jahr. Der Archivpfad ist frei konfigurierbar, damit er z. B. auf einem gemeinsam genutzten Ordner liegen kann.

### 11.3 Aktionsdateien und Validierung

Feste Aktionen liegen als YAML im Aktionsverzeichnis (Speicherort konfigurierbar, Sicherung über das Backup des Hosts). Beim Start und bei jeder Änderung (Hot Reload per Dateiwächter, plus `POST /api/v1/admin/reload`) wird jede Datei validiert: Teilzahl, Zeichengrenze, Kategorie, Test und Revert, Executor-Alias, Parameter, `inputs`/`outputs`, Lint. **Eine fehlerhafte Aktion blockiert die anderen nicht**: sie wird deaktiviert, mit Fehlertext in der UI und der Validierungsliste (`GET /api/v1/admin/validation`). Läufe, die bereits mit einer früheren Version freigegeben sind, behalten ihren Code (Archivkopie).

### 11.4 Audit

Append-only-Tabelle: Zeit, Akteur (Benutzer oder Client), Ereignis, Lauf, Aktion, Details. Ereignisse u. a.: Anforderung, Validierung, Dry-Run, Freigabe angelegt, freigegeben, abgelehnt, abgelaufen, Teilstart, Teilende, Test, Revert, Abbruch, Login, Fehlversuche, Token erzeugt und widerrufen, Konfiguration geladen, Speicher-Einreichung, Speicher-Freigabe freigegeben, abgelehnt oder abgelaufen, gespeicherte Aktion deaktiviert, aktiviert oder gelöscht, Hash-Abweichung vor einem Lauf, Lauf ohne Freigabe gestartet (`approval: none`), Dokument zur Ansicht eingereicht. Durchsuchbar (Filter nach Akteur, Aktion, Zeit, Zustand, Volltext über SQLite FTS5, **Vorschlag**) und per API lesbar. **Interne Hintergrundjobs** (Reload, Aufräumen, Statusabfragen) erscheinen nicht im Verlauf, nur im technischen Log von approk. Secrets und `secret`-Parameter stehen nicht im Audit.

### 11.5 Secrets in Logs

Secrets aus der Server-Konfiguration (Werte aus Umgebungsvariablen oder Dateien, als Secret gekennzeichnet) und `secret`-Parameter werden in allen Logs, im Audit und in Callbacks durch `***` ersetzt, bevor sie gespeichert werden. Grenze: abgewandelte Werte (kodiert, geteilt) erkennt die Maskierung nicht. Skripte sollen Secrets nur als „gesetzt/leer“ ausgeben.

## 12. UI

Mobile-first, als **PWA** (Manifest, installierbar), große Buttons, Hell/Dunkel. Die UI ist im Binary eingebettet (Go `embed`) und braucht keinen Build-Server zur Laufzeit. Der Service Worker cached nur die Oberfläche, keine API-Antworten (Vorschlag).

| Ansicht | Inhalt |
|---|---|
| Anmeldung | Benutzername, Passwort, TOTP |
| **Freigabe-Eingang** | offene Freigaben mit Zähler, sortiert nach Alter, Client, Aktion, Kategorie-Chips. Auch offene Speicher-Freigaben, gekennzeichnet als „Speicher-Freigabe“ |
| **Speicher-Freigabe** | einreichender Client, Aktions-ID, Versionsnummer, Freigabemodus, Parameterdefinitionen, jeder Teil mit Kategorie, Executor und Ziel, **vollständiger Code** (mit `precheck`, `test`, `revert`, `backup`) und `files:`, Lint-Hinweise, Unterschiede zur aktiven Version (Vorschlag). Buttons **Speichern** und **Ablehnen** (mit Grund) |
| **Freigabeansicht** | Client, Grund, Ticket, Parameter, jeder Teil mit Titel, Zweck, Kategorie-Chip (vom Bot vorgeschlagen, vom Menschen änderbar), Executor und Ziel, **vollständiger Code** (umbrechend, mit Syntax-Hervorhebung, Test, Revert, Backup), Dry-Run-Plan, Lint-Hinweise, Backup-Schalter (bei `irreversible`), Bindungs-Hash. Buttons **Freigeben** und **Ablehnen** (mit Grund). Bei `irreversible` zweiter Bestätigungsschritt |
| Aktionen | feste Aktionen als große Buttons, nach Gruppen, mit Quelle (`yaml` oder `saved`) und Versionsnummer. Parameterformular, Dry-Run-Knopf. Kennzeichnung „ohne Freigabe“ bei `approval: none`, zusätzlich „irreversibel, läuft ohne Bestätigung“ bei `irreversible`-Teilen. Für gespeicherte Aktionen: Deaktivieren, Aktivieren, Löschen (nur Mensch). Live-Status neben der Aktion (Stufe 2) |
| Läufe | laufende Läufe mit **Live-Log** (Server-Sent Events), Fortschritt pro Teil, Abbrechen |
| Verlauf und Archiv | abgeschlossene Läufe, Filter, Detailseite mit Code, Logs pro Teil, Tests, Revert |
| Audit | Suche und Filter |
| Ansichten (Stufe 1b) | Liste der eingereichten Dokumente; Dokumentseite unter eigener URL mit sicher gerendertem Markdown, Klartext oder Bild (3.2) |
| Verwaltung (Admin) | Benutzer, TOTP, Clients und Tokens (erzeugen, widerrufen, Rechte, Callback), Validierungsliste der Aktionen, Server-Konfiguration (lesend) |

Push aufs Handy: **Stufe 2 oder 3**, Ziel ist eine eigene App. Browser-Notifications (Web Push) nur als Zwischenlösung.

## 13. Schnittstellen: MCP und REST

### 13.1 MCP

Direkter MCP-Server (offizielles MCP-Go-SDK, Streamable HTTP, Endpunkt-Pfad Platzhalter `<MCP_PFAD>`), Authentifizierung per Client-Token. Optional kann approk zusätzlich als Server in einen MCP-Hub eingebunden werden. Freigaben gibt es über MCP **nicht**: auch MCP-Elicitation entscheidet nie über eine Freigabe.

Tools (jedes nur, wenn das Client-Recht es zulässt):

| Tool | Zweck |
|---|---|
| `approk_list_actions` | feste Aktionen mit Beschreibung, Parametern, Kategorie, Freigabepflicht |
| `action_<id>` | jede feste Aktion als eigenes Tool mit typisiertem Parameter-Schema (wenn `mcp.expose`). Antwort sofort mit `run_id`, `state`, `approval_url`. Optionaler Parameter `wait_seconds` wartet begrenzt auf das Ergebnis |
| `approk_run_action` | dasselbe generisch: `{action, params, reason, ticket, dry_run}` |
| `approk_submit_script` | Ad-hoc-Aktion einreichen (Format Abschnitt 13.3) |
| `approk_submit_action` | Aktionsdefinition zum Speichern einreichen (Recht `submit_action`, Format wie feste YAML-Aktionen, Abschnitt 5). Antwort mit `submission_id`, `state`, `version_no` |
| `approk_get_action_submission` | Zustand der eingereichten Version (`pending`, `active`, `superseded`, `denied`, `expired`) |
| `approk_get_run` | Zustand, Teile, Exit-Codes, Testergebnisse, Log-Pfad |
| `approk_get_logs` | Log eines Laufs oder Teils (Auszug, Zeilengrenze) |
| `approk_list_runs` | eigene Läufe, Filter nach Zustand und Aktion |
| `approk_get_approval` | Zustand der Freigabe zu einem Lauf |
| `approk_cancel_run` | Lauf abbrechen (Recht `cancel`) |
| `approk_search_audit` | Audit durchsuchen (Recht `read_audit`) |
| `approk_share_document` | Dokument zur Ansicht einreichen (Recht `share_document`, 3.2, Stufe 1b). Antwort mit `document_id`, `view_url` |

Hinweis (Vorschlag): Bei vielen festen Aktionen belegt ein Tool pro Aktion viel Kontext. Pro Client kann der Admin über `actions` steuern, welche Tools sichtbar sind.

### 13.2 REST (`/api/v1`)

JSON, Bearer-Token oder Sitzungs-Cookie. Fehler als JSON `{error, code, details}`.

| Methode und Pfad | Zweck |
|---|---|
| `POST /auth/login`, `POST /auth/logout` | Anmeldung (Passwort, TOTP) und Abmeldung |
| `POST /me/totp`, `DELETE /me/totp` | TOTP einrichten bzw. entfernen |
| `GET /actions`, `GET /actions/{id}` | Aktionen und Details |
| `POST /actions/{id}/runs` | Lauf anfordern `{params, reason, ticket, dry_run}` |
| `POST /action-submissions` | Aktionsdefinition zum Speichern einreichen (Recht `submit_action`) |
| `GET /action-submissions/{id}` | Zustand einer Speicher-Freigabe |
| `POST /action-submissions/{id}/approve`, `POST /action-submissions/{id}/deny` | Speicher-Freigabe entscheiden (nur Benutzer-Sitzung) |
| `POST /actions/{id}/disable`, `POST /actions/{id}/enable` | gespeicherte Aktion deaktivieren bzw. aktivieren (nur Benutzer-Sitzung) |
| `DELETE /actions/{id}` | gespeicherte Aktion löschen (Soft Delete, nur Benutzer-Sitzung) |
| `POST /runs` | Ad-hoc-Skript einreichen |
| `GET /runs`, `GET /runs/{id}` | Läufe auflisten, Detail |
| `GET /runs/{id}/logs?part=` | Log, `GET /runs/{id}/stream` als SSE |
| `POST /runs/{id}/cancel` | abbrechen |
| `POST /runs/{id}/dry-run` | Probelauf nachträglich starten (9.2) |
| `POST /runs/{id}/revert` | Revert nach `halted` oder `interrupted` anstoßen (Vorschlag, Freigabe nötig) |
| `GET /approvals` | Freigaben von Läufen und Speicher-Freigaben, mit Typ gekennzeichnet (nur Benutzer) |
| `GET /approvals/{id}` | Freigabe eines Laufs (nur Benutzer) |
| `POST /approvals/{id}/approve` | freigeben `{categories, backup, double_confirm}` (nur Benutzer-Sitzung) |
| `POST /approvals/{id}/deny` | ablehnen `{reason}` (nur Benutzer-Sitzung) |
| `GET /audit?q=&actor=&from=&to=` | Audit |
| `POST /documents`, `GET /documents/{id}` | Dokument zur Ansicht einreichen (Recht `share_document`) bzw. lesen (nur Benutzer-Sitzung), Stufe 1b |
| `GET/POST/DELETE /admin/users` | Benutzer verwalten |
| `GET/POST/DELETE /admin/clients`, `POST /admin/clients/{id}/rotate` | Clients, Tokens, Rechte, Callback |
| `POST /admin/reload`, `GET /admin/validation` | Aktionen neu laden, Validierungsfehler |
| `GET /healthz`, `GET /version` | Health und Version (ohne Anmeldung, ohne Details) |

### 13.3 Einreichformat für Ad-hoc-Skripte

Gleich für `approk_submit_script` und `POST /runs`:

```json
{
  "title": "Kurztitel",
  "reason": "Warum, in einem Satz",
  "ticket": "<TICKET_URL>",
  "params": { "name": "wert" },
  "parts": [
    {
      "id": "anlegen",
      "title": "Container anlegen",
      "purpose": "Ein Satz, weit gefasst",
      "category": "reversible",
      "executor": "<ALIAS>",
      "language": "bash",
      "targets": ["container:<NAME>"],
      "timeout": "120s",
      "outputs": [],
      "inputs": [],
      "code": "# --- ... ---\n...",
      "precheck": "...",
      "test":   { "run": "...", "retries": 12, "interval": "5s", "timeout": "90s" },
      "revert": { "run": "...", "test": { "run": "...", "retries": 1, "interval": "1s", "timeout": "10s" } },
      "backup": null
    }
  ],
  "dry_run": true
}
```

Der Server validiert wie bei festen Aktionen (Teilzahl, Zeichengrenze, Kategorie-Pflichtfelder, Executor erlaubt für Ad-hoc, Lint). `category` ist der Vorschlag des Bots. Antwort: `{run_id, state: "pending_approval", approval_url, warnings: []}`.

## 14. Konfiguration und Deployment

### 14.1 Server-Konfiguration

Eine YAML-Datei (Pfad per Flag oder Umgebungsvariable), Secrets nur per Umgebungsvariable oder Datei, nicht inline. Skizze (alle Werte in `<…>` sind Platzhalter, nichts davon ist entschieden):

```yaml
server:
  listen: "<ADRESSE>:<PORT>"
  base_url: "<URL>"            # für approval_url und Cookies
  trusted_proxies: []          # optional, falls ein Proxy davor steht
paths:
  data: "<DATENVERZEICHNIS>"   # SQLite
  actions: "<AKTIONSVERZEICHNIS>"
  archive: "<ARCHIVVERZEICHNIS>"
limits:
  parts: { max_count: <ZAHL>, soft_limit_chars: <ZAHL>, hard_limit_chars: <ZAHL> }
  part_timeout_default: <DAUER>
  part_timeout_max: <DAUER>
  run_timeout_max: <DAUER>
  max_parallel_runs: <ZAHL>
approvals: { ttl: <DAUER> }
locks: { wait_timeout: <DAUER> }
executors:
  host-ssh:
    type: ssh
    allow_adhoc: true
    host: "<HOST>"
    port: <PORT>
    user: "<BENUTZER>"
    key_file: "<SCHLUESSELDATEI>"
    known_hosts: "<KNOWN_HOSTS>"
    wrapper: "<WRAPPER_PFAD_AUF_DEM_ZIEL>"
  local:
    type: script
    allow_adhoc: false
auth: { password_hash: argon2id, session_ttl: <DAUER> }
```

### 14.2 Container

- Ein statisches Go-Binary, ein minimales Container-Image (Basis und Tools wie `bash`, `openssh-client`, optional `shellcheck`, `ruff` legt der Entwickler fest).
- Volumes: Datenverzeichnis, Aktionsverzeichnis, Archivverzeichnis, SSH-Schlüssel und `known_hosts` (nur lesend). Ports und Pfade sind Platzhalter (`<PORT>`, `<APPDATA>`). Kein `docker.sock` im Container.
- Umgebungsvariablen: Konfigurationspfad, Schlüssel zur Verschlüsselung von TOTP- und Callback-Secrets (`APPROK_SECRET_KEY`, Vorschlag), optionale Bootstrap-Zugangsdaten.
- Health-Endpunkt `/healthz`. TLS: **Entschieden (08.12.2026):** approk spricht HTTP und läuft hinter einem Reverse-Proxy, kein eigenes Zertifikat im Dienst. Passkey (Stufe 2) setzt HTTPS und feste Domain voraus.
- Sicherung: Datenverzeichnis (SQLite) und Aktionsverzeichnis, z. B. über das Backup des Hosts. Für SQLite wird vorher ein konsistenter Dump oder `VACUUM INTO` erzeugt (Vorschlag).

### 14.3 Repo und Projektstruktur (Vorschlag)

Repo `WackEarl/approk`, MIT-Lizenz, `SPEC.md` im Root. Layout: `cmd/approk`, `internal/{config,store,engine,executor,auth,api,mcp,web}`, `examples/`, `docs/`. Bausteine (Vorschlag): `net/http` aus der Standardbibliothek, `modernc.org/sqlite`, `golang.org/x/crypto` (argon2id), `pquerna/otp`, offizielles MCP-Go-SDK, UI als schlankes serverseitiges HTML mit wenig JavaScript.

## 15. Callbacks

Jeder Client hat eine eigene **Callback-URL** (Webhook). approk sendet `POST` mit JSON, wenn ein Lauf einen Zustand erreicht, den der Client wissen muss.

Ereignisse (Vorschlag): `approval_requested`, `approved`, `denied`, `expired`, `action_submission_approved`, `action_submission_denied`, `action_submission_expired`, `run_finished` (`succeeded`, `reverted`, `halted`, `queued_timeout`, `interrupted`).

Inhalt, **ohne Skriptinhalte, ohne Parameterwerte und ohne Secrets**:

```json
{
  "source": "approk",
  "event": "run_finished",
  "run_id": "…",
  "action": "log-level-setzen",
  "kind": "fixed",
  "state": "reverted",
  "started": "2026-12-08T02:30:00Z",
  "finished": "2026-12-08T02:31:12Z",
  "parts": [
    { "id": "wert-setzen", "category": "reversible", "state": "reverted",
      "exit_code": 0, "test_passed": true, "reverted": true },
    { "id": "neu-starten", "category": "safe", "state": "failed",
      "exit_code": 1, "test_passed": false, "reverted": false }
  ],
  "run_url": "<BASE_URL>/runs/<run_id>"
}
```

Ein Fehler beim Callback ändert nie das Ergebnis des Laufs. Wiederholung mit Backoff (Vorschlag: 5 Versuche), Ergebnis im Audit. **Entschieden (08.12.2026):** Signatur im Header `X-Approk-Signature: t=<unix>,v1=<HMAC-SHA256(secret, t + "." + body)>`, damit Wiederholungen erkennbar sind; zusätzlich Zustell-ID und Zeitlimit. Statt `log_path` enthält der Callback eine `run_url` auf die UI. Die Callback-URL ist `https` (oder `http` im LAN), Weiterleitungen werden nicht verfolgt (SSRF).

## 16. Sicherheit

- **Freigabe ist die Hauptkontrolle.** Ad-hoc-Code läuft auf dem Ziel mit den Rechten des Executors, die weit reichen können (etwa root). Deshalb: Der Mensch sieht den vollständigen Code, die Kategorien und den Plan, bevor etwas läuft. Die Vorschau darf nie gekürzt werden.
- **Bindung an den Code:** Hash über Code und Parameter, Ausführung nur aus der Archivkopie, Hash-Prüfung vor jedem Teil (4.7).
- **Bots können nicht freigeben,** nicht die Kategorie ändern und nicht ihre eigene Freigabe bestätigen. Die doppelte Bestätigung ist ein Mensch.
- **Keine Shell-Strings aus Parametern:** Parameter nur als Umgebungsvariablen, validiert nach Typ.
- **Tokens** nur gehasht, einzeln widerrufbar, mit minimalen Rechten pro Client. Passwörter mit argon2id. Verschlüsselte Ablage von TOTP- und Callback-Secrets.
- **Web:** `HttpOnly`, `Secure`, `SameSite=Strict`, CSRF-Schutz, strikte Content-Security-Policy, Login-Ratenlimit.
- **SSH:** Host-Key-Prüfung Pflicht, Forced-Command-Wrapper mit Namensprüfung, Symlink-Sperre und Zeitlimit, Schlüssel nur lesend im Container.
- **Geschützte Pfade:** Ob Bots bestimmte Laufwerke oder Pfade lesen oder beschreiben dürfen, legt der Betreiber fest. approk erzwingt das nicht technisch (ein Skript mit den Rechten des Executors könnte sie lesen). Die Kontrolle ist die Freigabe: Der Mensch sieht jeden Pfad im Code. **Entschieden (08.12.2026):** Es gibt eine allgemeine, konfigurierbare Liste von Pfadmustern (`ui.warn_paths`), Standard leer. Ein Treffer erzeugt eine Warnung in der Freigabeansicht und einen Audit-Eintrag, keine Blockade.
- **Falsche Kategorie:** Ohne Verbotsliste (Entscheidung Owner) fällt ein falsch als `safe` eingestufter Teil erst durch den Menschen oder nach dem Lauf auf. Gegenmittel im ersten Wurf: Hinweis in der Freigabeansicht (Abschnitt 8) und Audit.
- **Gespeicherte Aktionen:** Ein Bot kann eine Definition einreichen, die nach einmaliger Prüfung dauerhaft als feste Aktion läuft. Gegenmittel: Jede Version braucht eine eigene Speicher-Freigabe mit vollständigem, nie gekürztem Code; die aktive Version ist an `code_hash` und `version` gebunden und wird vor jedem Lauf geprüft; Löschen und Deaktivieren nur durch einen Menschen in der UI; Audit für Einreichung, Entscheidung und Zustandswechsel; Limit offener Freigaben pro Client (3.1).
- **`approval: none`:** Läufe fester und gespeicherter Aktionen mit `approval: none` laufen ohne Menschen, auch mit `irreversible`-Teilen. Bei YAML-Aktionen sieht den Code nur, wer die Datei pflegt; bei gespeicherten Aktionen prüft der Mensch ihn einmal in der Speicher-Freigabe. Gegenmittel: `none` nur mit eingeschränkten Parametern (feste Werteliste oder striktes, verankertes Muster, 4.6), Prüfung des gepinnten `code_hash` vor jedem Lauf, Kennzeichnung in der UI, Audit-Eintrag für jeden Lauf ohne Freigabe, Ratenlimit und Abklingzeit pro Aktion.
- **Ansicht:** Eingereichte Dokumente sind nicht ausführbar, können aber schädliches HTML enthalten. Gegenmittel: HTML-Bereinigung beim Rendern, strikte Content-Security-Policy, nur angemeldete Benutzer (3.2).
- **Dry-Run vor der Freigabe** führt ungeprüften Code aus (9.2): bei Ad-hoc-Skripten deshalb nur per Button nach der Sichtung (18, Punkt 3).
- **Denial of Service:** Ratenlimit, Limit offener Freigaben pro Client, Obergrenzen für Codegröße, Teilzahl, Logs (Vorschlag: Log-Größe pro Teil begrenzt, danach abgeschnitten mit Hinweis).
- **Aufbewahrung:** Archivierter Code und Logs können sensible Inhalte enthalten. Zugriff nur für Benutzer und Clients mit Leserecht.

## 17. Stufenplan

**Entschieden (08.12.2026):** Stufe 1 wird in zwei Schritte geteilt.

**Stufe 1a** (Kern):
- Login: lokale Benutzer mit Passwort, API-Token pro Client mit Rechten
- Aktionsmodell: feste Aktionen (YAML) und Ad-hoc-Skripte, konfigurierbare Obergrenze für Teile (`parts.max_count`), Zeichengrenze, `files:`, Kategorien `reversible`, `irreversible`, `safe`
- Freigabe einmal pro Aktion mit Codevorschau, Ablehnen, doppelte Bestätigung bei `irreversible` (außer bei `approval: none`), Bindung über `code_hash` und `binding_hash`
- Tests mit Wiederholung, Revert, Backup, Zeitlimit pro Teil, Sperre pro Ziel, Dry-Run
- SQLite, Archiv, durchsuchbares Audit
- REST-API und MCP-Server (generische Tools, ohne ein Tool pro fester Aktion)
- Executoren `script` und `ssh`
- Ratenlimit, Abklingzeit, YAML-Validierung mit Hot Reload
- mobile Web-UI als PWA (Freigabe-Eingang, Freigabeansicht, Aktionen, Läufe, Audit)
- „Aktion speichern“: gespeicherte Aktionen von Clients mit Recht `submit_action`, Speicher-Freigabe, Versionen in SQLite, Deaktivieren und Löschen durch einen Menschen (3.1)
- `approval: none` für alle Kategorien bei festen und gespeicherten Aktionen, mit eingeschränkten Parametern (4.1, 4.6)

**Stufe 1b** (Rest von Stufe 1):
- MCP-Tools pro fester Aktion (`action_<id>`)
- Live-Log per Server-Sent Events
- Callbacks
- TOTP
- Ansicht (nur lesen): Dokumente von Clients mit Recht `share_document`, eigene URL für angemeldete Benutzer (3.2)

**Stufe 2:**
- Executoren `docker` und `http`
- Live-Status neben festen Aktionen
- PWA-Feinschliff
- OIDC und Passkey
- Button „Restlichen Revert starten“ (7.2)

**Stufe 2 oder 3:** Push aufs Handy, Ziel eigene App, Browser-Notification nur als Zwischenlösung.

Externe Executor-Prozesse kommen nur bei Bedarf in einer späteren Stufe (Abschnitt 10).

**Spätere Versionen (Ausblick, nicht geplant):**
- **Webhook-Trigger für feste Aktionen:** Ein Endpunkt pro fester Aktion nimmt Aufrufe von außen an; der Absender weist sich per Signatur (HMAC) oder per Secret in der URL aus. Parameter kommen über ein JSON-Pfad-Mapping aus dem Body, der Body kann als Datei an die Aktion gehen. Bei `approval: none` bleiben die Parameter eingeschränkt (4.6).
- **Fileshare:** Einfaches Hoch- und Herunterladen mit Freigabe-Links mit Ablaufdatum, Größenlimits und Anmeldung, aufbauend auf der Ansicht (3.2).

## 18. Entscheidungen zu den offenen Punkten

Alle Punkte wurden im Review geklärt und am 08.12.2026 vom Owner freigegeben.

1. **Zeichengrenze – entschieden:** weich 6.000, hart 10.000 Zeichen pro Teil. Kommentare und Heredocs zählen mit. Dieselbe Grenze gilt für `revert`, `backup`, `test` und `precheck` (6.3).
2. **`files:` – entschieden:** ja, in Stufe 1, schlank: Größenlimit (Vorschlag 1 MiB je Datei), vollständig sichtbar in der Freigabeansicht, im `code_hash` enthalten (6.3).
3. **Dry-Run vor der Freigabe bei Ad-hoc-Code – entschieden:** kein automatischer Dry-Run vor der Freigabe bei Ad-hoc-Skripten, auch nicht mit Recht und Alias-Erlaubnis. Nur der Button „Probelauf starten“ nach der Sichtung des Codes. Bei festen Aktionen vom Admin läuft er automatisch (9.2).
4. **Code-Übergabe bei SSH – entschieden:** per Standardeingabe mit Kopf (Modus, IDs, Sprache, Länge, Env), kein gemeinsam sichtbares Verzeichnis (10.2).
5. **Executor-Erweiterung – entschieden:** in Stufe 1 einkompiliert über eine Registry. Externe Prozesse später nur bei Bedarf, über stdio mit JSON, kein gRPC (10).
6. **Revert nach `halted` – entschieden:** Stopp am irreversiblen Teil. Der Button „Restlichen Revert starten“ kommt in Stufe 2. In Stufe 1 reicht die genaue Meldung; Zurückdrehen geht über ein neues Ad-hoc-Skript mit Freigabe (7.2).
7. **Abbruch und Neustart – entschieden:** SIGTERM, nach 10 s SIGKILL, danach Revert. Bei SSH wird die ganze Prozessgruppe auf dem Ziel beendet. Der Wrapper legt eine PID-Datei ab, damit die UI bei `interrupted` zeigt, ob der Prozess noch läuft. Kein Auto-Resume (7.2).
8. **Freigabe-Frist und Wiedereinreichung – entschieden:** `approvals.ttl` Standard 24 h. Dedup statt `superseded`: eine identische offene Anforderung liefert den bestehenden Lauf zurück (9.1).
9. **`approval: none` bei festen Aktionen – Entschieden (08.12.2026):** `none` ist bei festen Aktionen (YAML und gespeichert) für alle Kategorien erlaubt (`safe`, `reversible`, `irreversible`). Bedingung: Jeder Parameter ist auf eine feste Werteliste oder ein striktes, verankertes Muster beschränkt, kein freier Text; sonst lehnt die Validierung ab (4.6). Ad-hoc-Skripte bleiben immer `required`. Mit `none` gibt es keine Freigabe und keine doppelte Bestätigung, auch `irreversible`-Teile laufen dann ohne Bestätigung; das ist die ausdrückliche Entscheidung des Owners, und die UI kennzeichnet solche Aktionen deutlich (4.1, 8).
10. **Rollen und Passwort-Recovery – entschieden:** Rollen `admin`, `approver`, `viewer`. Für den Anfang reicht ein Benutzer. Passwort-Reset nur per CLI im Container (`approk user reset-password`), Wiederherstellungscodes nur für TOTP.
11. **Lint – entschieden:** Syntaxfehler blockieren. `shellcheck` und `ruff` bleiben immer Warnung. Überschriften pro Block werden nicht erzwungen, nur Hinweis (6.1, 6.5).
12. **Hinweis bei auffälligen Mustern in `safe`-Teilen – entschieden:** als Hinweis ohne Blockade, mit kurzer konfigurierbarer Musterliste (8).
13. **Pfad-Warnung für geschützte Pfade – entschieden:** allgemeine, konfigurierbare Liste `ui.warn_paths`, Standard leer. Warnung in der Freigabeansicht und Audit-Eintrag, keine Blockade (16).
14. **Aufbewahrung – entschieden:** Archiv 180 Tage, Arbeitsordner nach dem Lauf löschen, bei `reverted`, `halted` und `interrupted` nach 7 Tagen. Audit 1 Jahr. Alles konfigurierbar.
15. **TLS – entschieden:** in Stufe 1 nur HTTP hinter dem Reverse-Proxy, kein eigenes Zertifikat im Dienst (14.2).
16. **Callback-Signatur und Ereignisse – entschieden:** `X-Approk-Signature: t=<unix>,v1=<HMAC-SHA256(secret, t + "." + body)>`, Zustell-ID und Zeitlimit. Ereignisliste wie in Abschnitt 15. Statt `log_path` eine `run_url`. Callback-URL nur `https` (oder `http` im LAN), keine Weiterleitungen.
17. **Schema und Bibliotheken – entschieden:** `modernc.org/sqlite` (ohne CGO), Migrationen als eingebettete, nummerierte SQL-Dateien mit eigener kleiner Routine, UI mit `html/template` und wenig JavaScript, Image auf Alpine mit `bash`, `openssh-client`, optional `shellcheck`, Multi-Arch `amd64` und `arm64`.
18. **Name und Namensraum – entschieden:** Repo `WackEarl/approk`, Go-Modul `github.com/WackEarl/approk`, Binary `approk`.
19. **Aktion speichern – Entschieden (08.12.2026):** Clients mit Recht `submit_action` reichen Aktionsdefinitionen ein; nach einer Speicher-Freigabe durch einen Menschen werden sie als feste, versionierte Aktion gespeichert, gebunden an `code_hash`. Jede neue Version braucht eine vollständige Speicher-Freigabe, bis dahin bleibt die alte aktiv. Gespeicherte Aktionen liegen in SQLite, nicht im Aktionsverzeichnis. Löschen nur durch einen Menschen in der UI (3.1). Stufe 1a.

## 19. Erfolgskriterium (Stufe 1)

approk läuft als Container. Feste Aktionen aus YAML und Ad-hoc-Skripte werden per MCP und REST angefordert. Eine Anforderung mit Freigabepflicht erscheint in der mobilen Web-UI mit Client, Aktion, Parametern, Teilen, Kategorien und vollständigem Code. Ein Mensch gibt frei oder lehnt ab. Tests, Revert, Dry-Run, Sperren, Archiv, Callback und Audit funktionieren.

Abnahmekriterien für Stufe 1 (**Vorschlag**):

- Ein Ad-hoc-Skript lässt sich einreichen, in der Freigabeansicht prüfen und freigeben; Lauf, Archiv und Callback sind korrekt.
- Ein bewusst fehlschlagender Teil löst den Revert aus.
- Ein `irreversible`-Teil stoppt den Rückweg mit genauer Meldung.
- Ablehnen funktioniert.
- Ein Neustart von approk verliert keine offene Freigabe.
- Ein Client reicht eine Aktionsdefinition zum Speichern ein; sie erscheint als Speicher-Freigabe mit vollständigem Code, wird freigegeben und ist danach als feste Aktion startbar. Eine neue Version derselben `id` braucht eine neue Speicher-Freigabe, bis dahin läuft die alte Version.
- `approval: none` wird bei eingeschränkten Parametern für alle Kategorien angenommen und bei freiem Text abgelehnt; die UI kennzeichnet solche Aktionen.

## 20. Tests

**Entschieden (08.12.2026):**

- Die Engine läuft in Tests gegen einen **Fake-Executor**, der Exit-Codes, Ausgaben, Zeitüberschreitungen und Abbrüche vorgibt, ohne echte Prozesse oder SSH.
- **Tabellentests** für die Engine sichern ab: Lebenszyklus und Zustandsübergänge, Reihenfolge des Reverts, Stopp am `irreversible`-Teil (`halted`), übersprungener Teil mit fehlgeschlagenem Test (kein Revert), Sperren pro Ziel, Dedup offener Freigaben sowie `code_hash` und `binding_hash` (auch nach Änderung von Kategorie oder Backup-Auswahl durch den Menschen).
- Validierung der Aktions-YAML und des Ad-hoc-Formats mit Beispieldateien, darunter die Beispiele aus Abschnitt 5.
- Der `ssh`-Executor wird gegen einen lokalen SSH-Server in einem Testcontainer geprüft, einschließlich Wrapper, Prozessgruppen-Abbruch und PID-Datei.
- Jeder Bugfix bekommt einen Regressionstest, der ohne den Fix fehlschlägt und mit dem Fix besteht.
- **Gespeicherte Aktionen:** Einreichen ohne Recht `submit_action` wird abgelehnt. Eine Einreichung erscheint als Speicher-Freigabe `pending` und ist vorher nicht startbar. Nach der Freigabe ist die Version aktiv und an `code_hash` gebunden. Eine neue Einreichung mit derselben `id` erzeugt eine neue Version mit eigener Speicher-Freigabe, während die alte aktiv bleibt; Ablehnen oder Ablaufen der neuen Version lässt die alte aktiv. Eine `id` einer YAML-Aktion wird beim Einreichen abgelehnt, eine später angelegte YAML-Datei mit der `id` einer gespeicherten Aktion wird deaktiviert. Deaktivieren, Aktivieren und Löschen gehen nur mit Benutzer-Sitzung, nicht mit Client-Token. Eine manipulierte gespeicherte Version (abweichender `code_hash` oder `version`) startet nicht und erzeugt einen Audit-Eintrag. Offene Speicher-Freigaben überleben einen Neustart.
- **`approval: none`:** Für `safe`, `reversible` und `irreversible` wird `none` angenommen, wenn alle Parameter eingeschränkt sind, und abgelehnt bei freiem `string` ohne `pattern`, bei nicht verankertem oder beliebigem Muster und bei Ad-hoc-Skripten. Ein Lauf mit `approval: none` und `irreversible`-Teil läuft ohne Freigabe und ohne doppelte Bestätigung und bekommt einen Audit-Eintrag.
- **Ansicht (Stufe 1b):** Einreichen ohne Recht `share_document` wird abgelehnt. Ein Dokument ist über seine URL nur für angemeldete Benutzer sichtbar und steht in der Liste. Markdown mit `<script>`, Event-Handlern oder `javascript:`-Links wird bereinigt, externe Bilder werden nicht geladen. Ein Dokument über dem Größenlimit wird abgelehnt. Es entsteht weder ein Lauf noch eine Freigabe, und es gibt einen Audit-Eintrag.
