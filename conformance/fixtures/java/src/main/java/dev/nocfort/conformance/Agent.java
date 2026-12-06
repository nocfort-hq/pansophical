// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0
package dev.nocfort.conformance;

import dev.langchain4j.agent.tool.P;
import dev.langchain4j.agent.tool.Tool;
import dev.langchain4j.model.chat.ChatModel;
import dev.langchain4j.model.openai.OpenAiChatModel;
import dev.langchain4j.service.AiServices;

import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.nio.file.StandardOpenOption;

/**
 * Conformance fixture agent on LangChain4j. Talks to OPENAI_BASE_URL; every tool it runs is
 * appended to $CONFORMANCE_TOOL_LOG as one JSON line (the answer key).
 */
public class Agent {
    interface Assistant {
        String chat(String message);
    }

    static void log(String name, String argsJson, String output, boolean isError) {
        // LangChain4j does not expose the model's tool call id to the tool, so the key has none.
        String line = "{\"name\":\"" + name + "\",\"arguments\":" + argsJson + ",\"output\":\""
                + output.replace("\"", "'") + "\",\"is_error\":" + isError + "}\n";
        try {
            Files.writeString(Path.of(System.getenv("CONFORMANCE_TOOL_LOG")), line, StandardCharsets.UTF_8,
                    StandardOpenOption.CREATE, StandardOpenOption.APPEND);
        } catch (IOException e) {
            throw new RuntimeException(e);
        }
    }

    public static class Tools {
        @Tool("Add two numbers")
        public synchronized String add(@P("a") int a, @P("b") int b) {
            String out = String.valueOf(a + b);
            log("add", "{\"a\":" + a + ",\"b\":" + b + "}", out, false);
            return out;
        }

        @Tool("Weather for a city")
        public synchronized String lookup(@P("city") String city) {
            String out = "sunny in " + city;
            log("lookup", "{\"city\":\"" + city + "\"}", out, false);
            return out;
        }

        @Tool("Always fails")
        public synchronized String fail(@P("reason") String reason) {
            log("fail", "{\"reason\":\"" + reason + "\"}", "error: " + reason, true);
            return "error: " + reason;
        }
    }

    public static void main(String[] args) {
        ChatModel model = OpenAiChatModel.builder()
                .baseUrl(System.getenv("OPENAI_BASE_URL")).apiKey("sk-conformance-secret-7f3a9c1d5e2b").modelName("scripted").build();
        Assistant assistant = AiServices.builder(Assistant.class).chatModel(model).tools(new Tools()).build();
        System.out.println(assistant.chat("Use the tools."));
    }
}
