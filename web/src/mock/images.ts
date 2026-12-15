/**
 * ImageService in mock mode (P0.14): every image the Designer "made" is the
 * same small checked PNG. An ID starting `missing` is NotFound, as an image
 * someone else's conversation made would be.
 */
import { create } from "@bufbuild/protobuf";
import { base64Decode } from "@bufbuild/protobuf/wire";
import { timestampNow } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError, type ConnectRouter } from "@connectrpc/connect";
import { GetImageResponseSchema, ImageService } from "@/gen/workbench/v1/images_pb";

/** A 24×16 PNG, blue and amber squares. */
export const MOCK_IMAGE_PNG = base64Decode(
  "iVBORw0KGgoAAAANSUhEUgAAABgAAAAQCAIAAACDRijCAAAAJUlEQVR42mNwy7uDFX3YEoAV4VLPMGrQiDaIVA241I8aNKINAgC4maMf8UZDxgAAAABJRU5ErkJggg==",
);

export function serveImages(router: ConnectRouter): void {
  router.service(ImageService, {
    async getImage(request) {
      if (!request.imageId) throw new ConnectError("image_id is required", Code.InvalidArgument);
      if (request.imageId.startsWith("missing")) throw new ConnectError("image not found", Code.NotFound);
      return create(GetImageResponseSchema, {
        imageId: request.imageId,
        contentType: "image/png",
        data: MOCK_IMAGE_PNG,
        prompt: "A mock image",
        createdAt: timestampNow(),
      });
    },
  });
}
