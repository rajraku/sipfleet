export type RTPStats = {
  sent: number;
  received: number;
  lost: number;
  jitter_ms: number;
  codec?: string;
  local?: string;
  remote?: string;
};

export type CallStatus = {
  state: "idle" | "dialing" | "ringing" | "incoming" | "active";
  direction?: "in" | "out";
  peer?: string;
  call_id?: string;
  since?: string;
  codec?: string;
  rtp: RTPStats;
};

export type Status = {
  id: number;
  reg: "off" | "registering" | "registered" | "failed";
  reg_error?: string;
  registered_at?: string;
  call: CallStatus;
  ptt: boolean;
  listeners: number;
};

export type Phone = {
  id: number;
  server_id: number;
  username: string;
  display_name: string;
  codecs: string[];
  dtmf: string;
  transport: string;
  expiry: number;
  nat: boolean;
  context: string;
  auto_answer: boolean;
  enabled: boolean;
  status: Status;
  log_entries: number;
};

export type Server = {
  id: number;
  name: string;
  kind: "lab" | "sip";
  host: string;
  port: number;
  domain: string;
  transport: string;
};

export type State = {
  version: string;
  sip: string;
  lab?: string;
  servers: Server[];
  phones: Phone[];
  max: number;
  user: string;
};

export type LogEntry = {
  seq: number;
  at: string;
  phone: number;
  kind: "sip" | "event" | "rtp";
  dir?: "in" | "out";
  remote?: string;
  start?: string;
  method?: string;
  status?: number;
  call_id?: string;
  cseq?: string;
  raw?: string;
  text?: string;
  rtp?: RTPStats;
};

export type Created = { id: number; username: string; password: string };
