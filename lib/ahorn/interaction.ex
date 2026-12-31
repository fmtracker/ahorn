defmodule Ahorn.Interaction do
  @moduledoc """
  One use of a command, button, menu or form, and the ways to answer it.

  A view that ends a command early, such as "not linked", is thrown with `halt/1` from wherever it is
  found out. Before a command deferred, the user gets it privately; after, as `respond/3` says.
  """
  alias Ahorn.{Discord, UI}

  defstruct [:raw, :id, :token, :app_id, :type, :user, :member, :guild_id, :name, :data]

  @types %{2 => :command, 3 => :component, 4 => :autocomplete, 5 => :modal}

  def new(raw) do
    data = raw["data"] || %{}

    %__MODULE__{
      raw: raw,
      id: raw["id"],
      token: raw["token"],
      app_id: raw["application_id"],
      type: @types[raw["type"]],
      user: get_in(raw, ["member", "user"]) || raw["user"],
      member: raw["member"],
      guild_id: raw["guild_id"],
      name: data["name"] || data["custom_id"],
      data: data
    }
  end

  # Reading.

  @doc "The subcommand's name, if any."
  def subcommand(i) do
    case i.data["options"] do
      [%{"type" => 1, "name" => name} | _] -> name
      _ -> nil
    end
  end

  def options(i) do
    case i.data["options"] do
      [%{"type" => 1} = sub | _] -> sub["options"] || []
      options -> options || []
    end
  end

  def option(i, name), do: Enum.find_value(options(i), &(&1["name"] == name && &1["value"]))

  @doc "The user of the option, or whoever runs the command."
  def target(i, name \\ "user") do
    case option(i, name) do
      nil -> i.user
      id -> i.data["resolved"]["users"][id]
    end
  end

  def attachment(i, name) do
    id = option(i, name)
    id && i.data["resolved"]["attachments"][id]
  end

  @doc "What was picked in a menu."
  def picked(i) do
    case i.data["values"] do
      [value | _] -> value
      _ -> raise ArgumentError, "nothing picked in #{inspect(i.name)}"
    end
  end

  @doc "What a form's input holds: its text, or the first value of a menu."
  def input(i, id) do
    Enum.find_value(i.data["components"] || [], "", fn
      %{"component" => %{"custom_id" => ^id} = input} -> input["value"] || List.first(input["values"] || []) || ""
      _ -> nil
    end)
  end

  @doc "How Discord shows a user, or a member of a server."
  def display_name(%{"user" => user} = member), do: member["nick"] || display_name(user)
  def display_name(user), do: user["global_name"] || user["username"]

  # Answering.

  @spec halt(map) :: no_return
  def halt(view), do: throw({:halt, view})

  def halt(color, title, body), do: halt(UI.notice(color, title, body))

  @doc "Answers with a message only the user sees."
  def whisper(i, view), do: Discord.respond(i, 4, UI.message(view, true), view.files) |> ok!()

  def choices(i, choices), do: Discord.respond(i, 8, %{choices: choices}) |> ok!()
  def modal(i, modal), do: Discord.respond(i, 9, modal) |> ok!()

  @doc """
  Defers the answer and shows the view `work` makes. Deferring and the work run at once, so the user
  does not wait for one after the other.

  - `:public` a new message; a halted view replaces it with a private one, so mistakes do not
    clutter the channel
  - `:private` a new message only the user sees
  - `:update` the message the button or menu is on; a halted view comes privately and leaves it
  """
  def respond(i, mode, work) do
    deferred = Task.async(fn -> defer(i, mode) end)

    result =
      try do
        {:ok, work.()}
      catch
        :throw, {:halt, view} ->
          {:halt, view}

        kind, reason ->
          Task.await(deferred, :infinity)
          :erlang.raise(kind, reason, __STACKTRACE__)
      end

    deferred |> Task.await(:infinity) |> ok!()

    case {mode, result} do
      {:public, {:halt, view}} -> fail_publicly(i, view)
      {:update, {:halt, view}} -> follow_up(i, view) |> ok!()
      {_, {_, view}} -> edit(i, view) |> ok!()
    end
  end

  defp defer(i, :public), do: Discord.respond(i, 5)
  defp defer(i, :private), do: Discord.respond(i, 5, %{flags: 64})
  defp defer(i, :update), do: Discord.respond(i, 6)

  defp fail_publicly(i, view) do
    case Discord.delete_response(i.app_id, i.token) do
      {:ok, _} -> follow_up(i, view)
      {:error, _} -> edit(i, view)
    end
    |> ok!()
  end

  @doc "Edits the answer given so far."
  def edit(i, view), do: Discord.edit_response(i.app_id, i.token, UI.message(view), view.files)

  @doc "Sends a further message only the user sees."
  def follow_up(i, view), do: Discord.follow_up(i.app_id, i.token, UI.message(view, true), view.files)

  defp ok!({:ok, _}), do: :ok
  defp ok!({:error, error}), do: raise(error)
end
