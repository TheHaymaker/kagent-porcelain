/** CrewSecretService in mock mode: the same rules as the server (P4.4). Values are dropped, never kept. */
import { create } from "@bufbuild/protobuf";
import { timestampFromDate, timestampNow } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError, type ConnectRouter } from "@connectrpc/connect";
import { CrewRole } from "@/gen/workbench/v1/crews_pb";
import { CrewSecretSchema, CrewSecretService, type CrewSecret } from "@/gen/workbench/v1/secrets_pb";
import { crewState, isPlatform, roleIn } from "./crews";
import type { World } from "./world";

interface Stored {
  secret: CrewSecret;
  createdBy: string;
}

const stores = new WeakMap<World, Map<string, Stored[]>>();

function store(world: World): Map<string, Stored[]> {
  let s = stores.get(world);
  if (!s) {
    s = new Map();
    stores.set(world, s);
    // The secret the seeded crm-lookup connector uses (mock/library.ts). The
    // CRM has refused it since, so its listing asks for a reconnect.
    s.set("crew_data", [
      {
        secret: create(CrewSecretSchema, {
          id: "sec_crew_data_crm-lookup-upstream",
          crewId: "crew_data",
          name: "crm-lookup-upstream",
          purpose: "Read-only key for the CRM",
          hint: "…",
          setBy: world.me,
          setAt: timestampFromDate(new Date(Date.now() - 12 * 24 * 3600_000)),
        }),
        createdBy: world.me.id,
      },
    ]);
  }
  return s;
}

/** A crew's stored secrets, for the Library's connector listings. Never a value: the mock keeps none. */
export function crewSecretsOf(world: World, crewId: string): CrewSecret[] {
  return (store(world).get(crewId) ?? []).map((s) => s.secret);
}

const NAME = /^[a-z]([a-z0-9-]{0,61}[a-z0-9])?$/;

function access(world: World, crewId: string): { member: boolean; changeAny: boolean } {
  const crew = crewState(world).crews.get(crewId);
  if (!crew || crew.archived) return { member: false, changeAny: false };
  if (isPlatform(world)) return { member: true, changeAny: true };
  const role = roleIn(world, crewId);
  return { member: role !== CrewRole.UNSPECIFIED, changeAny: role === CrewRole.MAINTAINER };
}

function hint(value: string): string {
  const chars = [...value];
  return chars.length < 12 ? "…" : `…${chars.slice(-4).join("")}`;
}

function out(world: World, s: Stored, changeAny: boolean): CrewSecret {
  return create(CrewSecretSchema, { ...s.secret, callerMayChange: changeAny || s.createdBy === world.me.id });
}

function checkValue(raw: string): string {
  const value = raw.replace(/[\r\n]+$/, "");
  if (value.trim() === "") throw new ConnectError("enter the secret", Code.InvalidArgument);
  if (value !== value.trim()) throw new ConnectError("the secret starts or ends with a space; paste it again without", Code.InvalidArgument);
  // eslint-disable-next-line no-control-regex
  if (/[\u0000-\u001f\u007f]/.test(value)) throw new ConnectError("the secret must be one line, with no line breaks or control characters", Code.InvalidArgument);
  if (new TextEncoder().encode(value).length > 8192) throw new ConnectError("the secret is too long (8192 bytes at most)", Code.InvalidArgument);
  return value;
}

export function serveSecrets(router: ConnectRouter, world: World): void {
  router.service(CrewSecretService, {
    async listCrewSecrets(request) {
      const a = access(world, request.crewId);
      if (!a.member) throw new ConnectError("not found", Code.NotFound);
      const list = store(world).get(request.crewId) ?? [];
      return { secrets: [...list].sort((x, y) => x.secret.name.localeCompare(y.secret.name)).map((s) => out(world, s, a.changeAny)), callerMayAdd: true };
    },
    async putCrewSecret(request) {
      const a = access(world, request.crewId);
      if (!a.member) throw new ConnectError("not found", Code.NotFound);
      if (!NAME.test(request.name)) throw new ConnectError("the name must be lowercase letters, digits and hyphens, starting with a letter (63 at most)", Code.InvalidArgument);
      const value = checkValue(request.value);
      const purpose = request.purpose.trim();
      if ([...purpose].length > 200) throw new ConnectError("say what it is for in 200 characters or fewer", Code.InvalidArgument);
      if (purpose.includes(value)) throw new ConnectError("the description must not contain the secret", Code.InvalidArgument);
      const list = store(world).get(request.crewId) ?? [];
      const existing = list.find((s) => s.secret.name === request.name);
      if (existing && !a.changeAny && existing.createdBy !== world.me.id)
        throw new ConnectError("only the person who entered this secret or a maintainer of the crew can replace it", Code.PermissionDenied);
      // Only the hint is kept: the mock has nowhere safe to keep a value.
      const secret = create(CrewSecretSchema, {
        id: existing?.secret.id ?? `sec_${request.crewId}_${request.name}`,
        crewId: request.crewId,
        name: request.name,
        purpose: purpose || existing?.secret.purpose || "",
        hint: hint(value),
        setBy: world.me,
        setAt: timestampNow(),
      });
      const stored: Stored = { secret, createdBy: existing?.createdBy ?? world.me.id };
      store(world).set(request.crewId, [...list.filter((s) => s !== existing), stored]);
      return { secret: out(world, stored, a.changeAny), replaced: !!existing };
    },
    async forgetCrewSecret(request) {
      const a = access(world, request.crewId);
      if (!a.member) throw new ConnectError("not found", Code.NotFound);
      const list = store(world).get(request.crewId) ?? [];
      const existing = list.find((s) => s.secret.name === request.name);
      if (!existing) throw new ConnectError("not found", Code.NotFound);
      if (!a.changeAny && existing.createdBy !== world.me.id)
        throw new ConnectError("only the person who entered this secret or a maintainer of the crew can forget it", Code.PermissionDenied);
      store(world).set(request.crewId, list.filter((s) => s !== existing));
      return {};
    },
  });
}
