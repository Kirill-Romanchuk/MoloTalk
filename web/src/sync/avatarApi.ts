import { timestampMs } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError, createClient, type Transport } from "@connectrpc/connect";
import { MediaService } from "@api/molotalk/v1/media_pb";
import { AttachmentPurpose, AttachmentStatus } from "@api/molotalk/v1/types_pb";

export interface UploadTicket {
  id: string;
  url: string;
  expiresAt: number;
  contentType: string;
}

export interface AvatarApi {
  prepare(token: string, file: File, signal: AbortSignal): Promise<UploadTicket>;
  put(ticket: UploadTicket, file: File, signal: AbortSignal): Promise<void>;
  complete(token: string, id: string, signal: AbortSignal): Promise<void>;
  thumbnail(token: string, id: string, signal: AbortSignal): Promise<Blob>;
}

export interface MessageFileApi extends AvatarApi {
  download(token: string, id: string, signal: AbortSignal): Promise<Blob>;
}

export const MAX_MESSAGE_FILE_BYTES = 20 * 1024 * 1024;
export const MESSAGE_FILE_ACCEPT = ".jpg,.jpeg,.png,.gif,.pdf,.docx";

const messageTypes: Record<string, string> = {
  jpg: "image/jpeg", jpeg: "image/jpeg", png: "image/png", gif: "image/gif", pdf: "application/pdf",
  docx: "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
};

export function messageFileContentType(filename: string): string | undefined {
  const dot = filename.lastIndexOf(".");
  const extension = filename.slice(dot + 1).toLowerCase();
  return dot >= 0 && Object.hasOwn(messageTypes, extension) ? messageTypes[extension] : undefined;
}

function options(token: string, signal: AbortSignal) {
  return { headers: { Authorization: "Bearer " + token }, timeoutMs: 35_000, signal };
}

function browserURL(raw: string): URL {
  const url = new URL(raw);
  if (url.protocol !== "https:" || url.username || url.password || url.hash) {
    throw new ConnectError("invalid media endpoint", Code.DataLoss);
  }
  return url;
}

function browserOptions(signal: AbortSignal): RequestInit {
  return {
    credentials: "omit", redirect: "error", referrerPolicy: "no-referrer", cache: "no-store",
    signal: AbortSignal.any([signal, AbortSignal.timeout(20_000)]),
  };
}

export function createAvatarApi(transport: Transport): AvatarApi {
  return createFileApi(transport, AttachmentPurpose.AVATAR);
}

export function createMessageFileApi(transport: Transport): MessageFileApi {
  return createFileApi(transport, AttachmentPurpose.MESSAGE_ATTACHMENT);
}

function createFileApi(transport: Transport, purpose: AttachmentPurpose): MessageFileApi {
  const client = createClient(MediaService, transport);
  async function get(token: string, id: string, thumbnail: boolean, signal: AbortSignal) {
    const link = await client.getDownloadURL({ attachmentId: id, thumbnail }, options(token, signal));
    const response = await fetch(browserURL(link.url), browserOptions(signal));
    if (!response.ok || (thumbnail && response.headers.get("Content-Type")?.split(";")[0] !== "image/png")) {
      throw new ConnectError("attachment unavailable", Code.Unavailable);
    }
    return response.blob();
  }
  return {
    async prepare(token, file, signal) {
      const contentType = purpose === AttachmentPurpose.AVATAR ? file.type : messageFileContentType(file.name);
      if (!contentType) throw new ConnectError("unsupported attachment type", Code.InvalidArgument);
      const upload = await client.prepareUpload({
        filename: file.name, sizeBytes: file.size, contentType, purpose,
      }, options(token, signal));
      const types = Object.entries(upload.requiredHeaders);
      if (types.length !== 1 || types[0][0].toLowerCase() !== "content-type" || types[0][1] !== contentType ||
        !upload.attachmentId || !upload.uploadExpiresAt) {
        throw new ConnectError("invalid attachment upload response", Code.DataLoss);
      }
      return { id: upload.attachmentId, url: browserURL(upload.uploadUrl).href,
        expiresAt: timestampMs(upload.uploadExpiresAt), contentType: types[0][1] };
    },
    async put(ticket, file, signal) {
      const response = await fetch(ticket.url, {
        ...browserOptions(signal), method: "PUT", headers: { "Content-Type": ticket.contentType }, body: file,
      });
      if (!response.ok) throw new ConnectError("attachment upload failed", Code.Unavailable);
    },
    async complete(token, id, signal) {
      const response = await client.completeUpload({ attachmentId: id }, options(token, signal));
      if (response.attachment?.id !== id || response.attachment.status !== AttachmentStatus.READY) {
        throw new ConnectError("attachment is not ready", Code.FailedPrecondition);
      }
    },
    async thumbnail(token, id, signal) {
      return get(token, id, true, signal);
    },
    download(token, id, signal) { return get(token, id, false, signal); },
  };
}
