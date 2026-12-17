/**
 * Puts one page in each of its states (P2.24): the mock world, with the
 * named RPCs made to hang, fail or come back empty. Methods are named as
 * in the proto, e.g. "ListBots".
 */
import { create } from "@bufbuild/protobuf";
import { Code, ConnectError, type Interceptor } from "@connectrpc/connect";
import { setApiTransport } from "@/api/transport";
import { normaliseConfig, setConfig } from "@/config";
import { createMockTransport } from "@/mock/transport";
import { resetMockWorld, type World } from "@/mock/world";

export type RpcFate = "hang" | "fail" | "empty";

/** The message a failed call carries (Unavailable from the server), as friendlyError shows it. */
export const DOWN = "Something went wrong on our side. Try again in a moment.";

export function useMockWorldWhere(fates: Record<string, RpcFate>): World {
  setConfig(normaliseConfig({ mock: true }));
  const world = resetMockWorld(0);
  const fate: Interceptor = (next) => async (req) => {
    switch (fates[req.method.name]) {
      case "hang":
        return new Promise<never>(() => {});
      case "fail":
        throw new ConnectError("unavailable", Code.Unavailable);
      case "empty": {
        const res = await next(req);
        return res.stream ? res : { ...res, message: create(req.method.output) };
      }
      default:
        return next(req);
    }
  };
  setApiTransport(createMockTransport(world, { interceptors: [fate] }));
  return world;
}
