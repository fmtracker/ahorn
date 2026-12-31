defmodule Ahorn.LogJSON do
  @moduledoc "Logs as one JSON object a line, for AHORN_LOG_FORMAT=json."

  def format(%{level: level, meta: meta} = event, _config) do
    text = :logger_formatter.format(event, %{template: [:msg], single_line: true}) |> IO.chardata_to_string()
    time = DateTime.from_unix!(meta.time, :microsecond) |> DateTime.to_iso8601()
    [JSON.encode_to_iodata!(%{time: time, level: level, msg: String.replace_invalid(text)}), ?\n]
  end
end
