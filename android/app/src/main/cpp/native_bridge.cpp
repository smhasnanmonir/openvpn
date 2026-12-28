// SPDX-License-Identifier: MPL-2.0
//
// JNI boundary. All OpenVPN protocol/crypto work is performed by OpenVPN 3
// Core. This file owns JNI object/thread lifetimes and translates between the
// core callbacks and the small Kotlin interface in nativevpn/NativeCallbacks.kt.

#include <jni.h>
#include <pthread.h>

#include <algorithm>
#include <atomic>
#include <cctype>
#include <chrono>
#include <condition_variable>
#include <cstring>
#include <cstdlib>
#include <memory>
#include <mutex>
#include <sstream>
#include <stdexcept>
#include <string>
#include <thread>
#include <vector>

#include <openvpn/common/version.hpp>

#include "engine_adapter/callbacks.hpp"
#include "engine_adapter/ovpn_client.hpp"

namespace {

// A JavaVM is valid for the process lifetime; the pointer is set once in
// JNI_OnLoad before any callback thread can attach.
std::atomic<JavaVM *> g_vm{nullptr};
pthread_key_t g_callback_thread_key;
std::atomic<bool> g_callback_thread_key_created{false};

// Threads attached lazily by env_for_callback() (for example Core's internal
// helper threads) must detach before they exit. The pthread key destructor runs
// on thread exit and detaches only threads that we attached.
void detach_callback_thread(void *)
{
    JavaVM *vm = g_vm.load();
    if (vm == nullptr)
        return;
    JNIEnv *env = nullptr;
    if (vm->GetEnv(reinterpret_cast<void **>(&env), JNI_VERSION_1_6) == JNI_OK)
        vm->DetachCurrentThread();
}

// Volatile overwrite followed by a release of the heap buffer. Used for
// credentials and other secret material held in std::string.
void secure_wipe(std::string &value)
{
    if (!value.empty())
    {
        volatile char *p = value.data();
        for (std::size_t i = 0; i < value.size(); ++i)
            p[i] = 0;
    }
    value.clear();
    std::string().swap(value);
}

std::string bytes_to_std(JNIEnv *env, jbyteArray value)
{
    if (env == nullptr || value == nullptr)
        return {};
    const jsize len = env->GetArrayLength(value);
    if (len <= 0)
        return {};
    std::string out(static_cast<std::size_t>(len), '\0');
    env->GetByteArrayRegion(value, 0, len, reinterpret_cast<jbyte *>(&out[0]));
    if (env->ExceptionCheck())
    {
        env->ExceptionClear();
        secure_wipe(out);
        return {};
    }
    return out;
}

jbyteArray bytes_to_java(JNIEnv *env, const std::string &value)
{
    if (env == nullptr)
        return nullptr;
    const std::size_t raw_len = std::min<std::size_t>(value.size(), 0x7fffffffU);
    const jsize len = static_cast<jsize>(raw_len);
    jbyteArray out = env->NewByteArray(len);
    if (out == nullptr)
    {
        env->ExceptionClear();
        return nullptr;
    }
    if (len > 0)
    {
        env->SetByteArrayRegion(out, 0, len, reinterpret_cast<const jbyte *>(value.data()));
        if (env->ExceptionCheck())
        {
            env->ExceptionClear();
            env->DeleteLocalRef(out);
            return nullptr;
        }
    }
    return out;
}

std::string lower_ascii(std::string value)
{
    std::transform(value.begin(), value.end(), value.begin(), [](unsigned char c)
                   { return static_cast<char>(std::tolower(c)); });
    return value;
}

bool contains_sensitive_marker(const std::string &lower)
{
    // Must stay in sync with LogSanitizer.markers in
    // app/src/main/java/com/smhasnan/openvpn/util/LogSanitizer.kt
    // (audit 2026-11-12, finding 2 and review 2026-12-28 A14/A23: both lists
    // change together).
    static const char *const markers[] = {
        "password",
        "passphrase",
        "private key",
        "begin certificate",
        "begin rsa private",
        "-----begin",
        "auth-token",
        "auth_token",
        "session_id",
        "session token",
        // Providers sometimes inline credentials directly after these directives,
        // and merge/eval errors quote profile text verbatim.
        "auth-user-pass",
        "proxy-user-pass",
        "proxy-password",
        // Static/tls-crypt key material and inline key blocks.
        "static key",
        "tls-crypt-v2",
        "<tls-auth>",
        "<tls-crypt>",
        "<key>",
        // Dynamic challenge CRV1 cookie (state ID + encoded username).
        "crv1",
    };
    for (const char *marker : markers)
    {
        if (lower.find(marker) != std::string::npos)
            return true;
    }
    return false;
}

// Never let a log line carrying credentials or key material reach Kotlin.
std::string sanitize_log(const std::string &line)
{
    if (contains_sensitive_marker(lower_ascii(line)))
        return "[redacted: sensitive log line]";
    if (line.size() > 2048)
        return line.substr(0, 2048) + "...[truncated]";
    return line;
}

std::string sanitize_error(const std::string &message)
{
    if (contains_sensitive_marker(lower_ascii(message)))
        return "[redacted: sensitive error]";
    std::string out = message;
    if (out.size() > 1024)
        out = out.substr(0, 1024) + "...[truncated]";
    return out;
}

std::string json_escape(const std::string &in)
{
    std::string out;
    out.reserve(in.size() + 8);
    for (unsigned char c : in)
    {
        switch (c)
        {
        case '"':
            out += "\\\"";
            break;
        case '\\':
            out += "\\\\";
            break;
        case '\n':
            out += "\\n";
            break;
        case '\r':
            out += "\\r";
            break;
        case '\t':
            out += "\\t";
            break;
        default:
            if (c < 0x20)
            {
                static const char hex[] = "0123456789abcdef";
                out += "\\u00";
                out += hex[(c >> 4) & 0x0f];
                out += hex[c & 0x0f];
            }
            else
            {
                out += static_cast<char>(c);
            }
        }
    }
    return out;
}

std::string bool_json(bool value)
{
    return value ? "true" : "false";
}

bool callback_exception(JNIEnv *env)
{
    if (env->ExceptionCheck())
    {
        env->ExceptionClear();
        return true;
    }
    return false;
}

void wipe_provide_creds(openvpn::ClientAPI::ProvideCreds &creds)
{
    secure_wipe(creds.username);
    secure_wipe(creds.password);
    secure_wipe(creds.http_proxy_user);
    secure_wipe(creds.http_proxy_pass);
    secure_wipe(creds.response);
    secure_wipe(creds.dynamicChallengeCookie);
}

void wipe_stack_credentials(std::string &config,
                            std::string &username,
                            std::string &password,
                            std::string &response,
                            std::string &key_password,
                            std::string &dynamic_cookie)
{
    secure_wipe(config);
    secure_wipe(username);
    secure_wipe(password);
    secure_wipe(response);
    secure_wipe(key_password);
    secure_wipe(dynamic_cookie);
}

struct ProvideCredsWiper
{
    openvpn::ClientAPI::ProvideCreds &creds;
    explicit ProvideCredsWiper(openvpn::ClientAPI::ProvideCreds &value)
        : creds(value)
    {
    }
    ~ProvideCredsWiper()
    {
        wipe_provide_creds(creds);
    }
};

struct ConfigWiper
{
    openvpn::ClientAPI::Config &cfg;
    explicit ConfigWiper(openvpn::ClientAPI::Config &value)
        : cfg(value)
    {
    }
    ~ConfigWiper()
    {
        secure_wipe(cfg.content);
        secure_wipe(cfg.privateKeyPassword);
    }
};

class JniSession final : public monirvpn::EngineCallbacks
{
  public:
    JniSession(JNIEnv *env, jobject callbacks)
    {
        if (env == nullptr || callbacks == nullptr)
            throw std::runtime_error("Invalid callback object");
        env->GetJavaVM(&vm_);
        if (vm_ != nullptr)
            g_vm.store(vm_);
        jobject global = env->NewGlobalRef(callbacks);
        if (global == nullptr)
            throw std::runtime_error("Could not create callback global reference");
        callbacks_ = global;
        jclass cls = env->GetObjectClass(callbacks);
        if (cls == nullptr)
        {
            callback_exception(env);
            env->DeleteGlobalRef(callbacks_);
            callbacks_ = nullptr;
            throw std::runtime_error("NativeCallbacks has an incompatible signature");
        }
        auto fail_constructor = [&]() {
            callback_exception(env);
            env->DeleteLocalRef(cls);
            env->DeleteGlobalRef(callbacks_);
            callbacks_ = nullptr;
            throw std::runtime_error("NativeCallbacks has an incompatible signature");
        };
        event_mid_ = env->GetMethodID(cls, "onEngineEvent", "([B[BZZ)V");
        if (event_mid_ == nullptr || callback_exception(env))
            fail_constructor();
        log_mid_ = env->GetMethodID(cls, "onEngineLog", "([B)V");
        if (log_mid_ == nullptr || callback_exception(env))
            fail_constructor();
        tun_mid_ = env->GetMethodID(cls, "onTunEstablish", "([B)I");
        if (tun_mid_ == nullptr || callback_exception(env))
            fail_constructor();
        protect_mid_ = env->GetMethodID(cls, "onProtectSocket", "(I)Z");
        if (protect_mid_ == nullptr || callback_exception(env))
            fail_constructor();
        challenge_mid_ = env->GetMethodID(cls, "onChallenge", "([BZZ[B)V");
        if (challenge_mid_ == nullptr || callback_exception(env))
            fail_constructor();
        env->DeleteLocalRef(cls);
    }

    ~JniSession() override
    {
        terminal_stop_.store(true);
        disconnect();
        {
            std::lock_guard<std::mutex> lock(mutex_);
            secure_wipe(config_);
        }
        JNIEnv *env = nullptr;
        bool attached = false;
        if (vm_ != nullptr)
        {
            const jint result = vm_->GetEnv(reinterpret_cast<void **>(&env), JNI_VERSION_1_6);
            if (result == JNI_EDETACHED)
            {
                vm_->AttachCurrentThread(&env, nullptr);
                attached = true;
            }
        }
        if (env != nullptr && callbacks_ != nullptr)
            env->DeleteGlobalRef(callbacks_);
        callbacks_ = nullptr;
        if (attached && vm_ != nullptr)
            vm_->DetachCurrentThread();
    }

    bool connect(const std::string &config,
                 const std::string &username,
                 const std::string &password,
                 const std::string &response,
                 const std::string &key_password,
                 bool block_unused_families,
                 bool strict_compression)
    {
        std::lock_guard<std::mutex> lock(mutex_);
        if (running_ || terminal_stop_.load())
            return false;
        if (thread_.joinable())
            thread_.join();
        config_ = config;
        dynamic_cookie_.clear();
        username_ = username;
        password_ = password;
        response_ = response;
        key_password_ = key_password;
        block_unused_families_ = block_unused_families;
        strict_compression_ = strict_compression;
        dynamic_challenge_pending_ = false;
        return start_locked();
    }

    // Non-blocking stop signal for the main thread. The worker is joined later
    // by disconnect()/the destructor on a background thread.
    void request_stop()
    {
        std::shared_ptr<monirvpn::OvpnClient> client;
        {
            std::lock_guard<std::mutex> lock(mutex_);
            terminal_stop_.store(true);
            stop_requested_.store(true);
            client = client_;
        }
        if (client)
            client->stop();
    }

    void disconnect()
    {
        std::shared_ptr<monirvpn::OvpnClient> client;
        {
            std::lock_guard<std::mutex> lock(mutex_);
            stop_requested_.store(true);
            client = client_;
        }
        // OpenVPNClient::stop() is a no-op until Core enables foreign-thread
        // stop access near the end of connect_setup(). Keep signalling while
        // the worker is still running so a stop that arrives in that window is
        // not lost (and the join below cannot hang forever).
        while (running_.load())
        {
            if (client)
                client->stop();
            std::unique_lock<std::mutex> lock(done_mutex_);
            done_cv_.wait_for(lock, std::chrono::milliseconds(100), [this]
                              { return !running_.load(); });
        }
        if (thread_.joinable())
            thread_.join();
        {
            std::lock_guard<std::mutex> lock(mutex_);
            client_.reset();
            {
                std::lock_guard<std::mutex> done_lock(done_mutex_);
                running_ = false;
            }
            wipe_credentials_locked();
        }
    }

    bool respond_to_challenge(const std::string &response,
                              const std::string &username,
                              const std::string &password,
                              const std::string &key_password)
    {
        if (terminal_stop_.load())
            return false;
        std::string cookie;
        {
            std::lock_guard<std::mutex> lock(mutex_);
            if (client_)
            {
                cookie = client_->dynamic_challenge_cookie();
                // The cookie is a secret (CRV1 state ID + encoded username):
                // clear it from the old client immediately after copying it.
                client_->clear_dynamic_challenge_cookie();
            }
        }
        // The stored credentials were wiped after the previous provide_creds;
        // the challenge response path receives them again from the service.
        disconnect();
        bool started = false;
        {
            std::lock_guard<std::mutex> lock(mutex_);
            username_ = username;
            password_ = password;
            key_password_ = key_password;
            response_ = response;
            dynamic_cookie_ = cookie;
            dynamic_challenge_pending_ = false;
            if (!running_)
                started = start_locked();
        }
        secure_wipe(cookie);
        return started;
    }

    bool reconnect(int seconds)
    {
        std::shared_ptr<monirvpn::OvpnClient> client;
        {
            std::lock_guard<std::mutex> lock(mutex_);
            client = client_;
        }
        if (!client)
            return false;
        client->reconnect(seconds);
        return true;
    }

    bool resume()
    {
        std::shared_ptr<monirvpn::OvpnClient> client;
        {
            std::lock_guard<std::mutex> lock(mutex_);
            client = client_;
        }
        if (!client)
            return false;
        client->resume();
        return true;
    }

    std::string stats_json()
    {
        std::shared_ptr<monirvpn::OvpnClient> client;
        {
            std::lock_guard<std::mutex> lock(mutex_);
            client = client_;
        }
        std::ostringstream os;
        os << '{';
        if (client)
        {
            try
            {
                const auto bundle = client->stats_bundle();
                const int count = monirvpn::OvpnClient::stats_n();
                const int limit = std::min<int>(count, static_cast<int>(bundle.size()));
                for (int i = 0; i < limit; ++i)
                {
                    if (i)
                        os << ',';
                    os << '"' << json_escape(monirvpn::OvpnClient::stats_name(i)) << "\":"
                       << bundle[static_cast<std::size_t>(i)];
                }
            }
            catch (...)
            {
            }
        }
        os << '}';
        return os.str();
    }

    std::string connection_info_json()
    {
        std::shared_ptr<monirvpn::OvpnClient> client;
        {
            std::lock_guard<std::mutex> lock(mutex_);
            client = client_;
        }
        std::ostringstream os;
        os << '{';
        if (client)
        {
            try
            {
                const auto info = client->connection_info();
                os << "\"defined\":" << bool_json(info.defined);
                os << ",\"serverHost\":\"" << json_escape(info.serverHost) << '"';
                os << ",\"serverPort\":\"" << json_escape(info.serverPort) << '"';
                os << ",\"serverProto\":\"" << json_escape(info.serverProto) << '"';
                os << ",\"serverIp\":\"" << json_escape(info.serverIp) << '"';
                os << ",\"vpnIp4\":\"" << json_escape(info.vpnIp4) << '"';
                os << ",\"vpnIp6\":\"" << json_escape(info.vpnIp6) << '"';
                os << ",\"vpnMtu\":\"" << json_escape(info.vpnMtu) << '"';
                os << ",\"gw4\":\"" << json_escape(info.gw4) << '"';
                os << ",\"gw6\":\"" << json_escape(info.gw6) << '"';
                os << ",\"clientIp\":\"" << json_escape(info.clientIp) << '"';
                os << ",\"tunName\":\"" << json_escape(info.tunName) << '"';
            }
            catch (...)
            {
            }
        }
        os << '}';
        return os.str();
    }

    bool is_running() const
    {
        return running_.load();
    }

    // EngineCallbacks
    void on_event(const std::string &name, const std::string &info, bool error, bool fatal) override
    {
        std::string safe_info;
        if (name == "DYNAMIC_CHALLENGE")
        {
            dynamic_challenge_pending_ = true;
            // The raw info is the CRV1 cookie (state ID and encoded username).
            // Only the human-readable challenge prompt crosses to Kotlin.
            openvpn::ClientAPI::DynamicChallenge challenge;
            if (openvpn::ClientAPI::OpenVPNClientHelper::parse_dynamic_challenge(info, challenge))
                safe_info = challenge.challenge;
        }
        else
        {
            safe_info = sanitize_error(info);
        }
        JNIEnv *env = env_for_callback();
        if (env == nullptr || callbacks_ == nullptr || event_mid_ == nullptr)
            return;
        jbyteArray jname = bytes_to_java(env, name);
        jbyteArray jinfo = bytes_to_java(env, safe_info);
        if (jname != nullptr && jinfo != nullptr)
            env->CallVoidMethod(callbacks_, event_mid_, jname, jinfo, static_cast<jboolean>(error), static_cast<jboolean>(fatal));
        if (jname != nullptr)
            env->DeleteLocalRef(jname);
        if (jinfo != nullptr)
            env->DeleteLocalRef(jinfo);
        callback_exception(env);
    }

    void on_log(const std::string &line) override
    {
        JNIEnv *env = env_for_callback();
        if (env == nullptr || callbacks_ == nullptr || log_mid_ == nullptr)
            return;
        const std::string safe = sanitize_log(line);
        jbyteArray jline = bytes_to_java(env, safe);
        if (jline != nullptr)
            env->CallVoidMethod(callbacks_, log_mid_, jline);
        if (jline != nullptr)
            env->DeleteLocalRef(jline);
        callback_exception(env);
    }

    bool on_protect_socket(int fd, const std::string &remote, bool ipv6) override
    {
        (void)remote;
        (void)ipv6;
        JNIEnv *env = env_for_callback();
        if (env == nullptr || callbacks_ == nullptr || protect_mid_ == nullptr)
            return false;
        const jboolean result = env->CallBooleanMethod(callbacks_, protect_mid_, static_cast<jint>(fd));
        if (callback_exception(env))
            return false;
        return result == JNI_TRUE;
    }

    int on_establish_tun(const std::string &config_json) override
    {
        JNIEnv *env = env_for_callback();
        if (env == nullptr || callbacks_ == nullptr || tun_mid_ == nullptr)
            return -1;
        jbyteArray jjson = bytes_to_java(env, config_json);
        if (jjson == nullptr)
            return -1;
        const jint fd = env->CallIntMethod(callbacks_, tun_mid_, jjson);
        env->DeleteLocalRef(jjson);
        if (callback_exception(env))
            return -1;
        return static_cast<int>(fd);
    }

    void on_challenge(const std::string &challenge,
                      bool echo,
                      bool response_required,
                      const std::string &state_id) override
    {
        (void)state_id;
        JNIEnv *env = env_for_callback();
        if (env == nullptr || callbacks_ == nullptr || challenge_mid_ == nullptr)
            return;
        jbyteArray jchallenge = bytes_to_java(env, challenge);
        // The state ID comes from the CRV1 cookie and is never needed by
        // Kotlin; keep it from crossing JNI.
        jbyteArray jstate = bytes_to_java(env, std::string());
        if (jchallenge != nullptr && jstate != nullptr)
            env->CallVoidMethod(callbacks_,
                                challenge_mid_,
                                jchallenge,
                                static_cast<jboolean>(echo),
                                static_cast<jboolean>(response_required),
                                jstate);
        if (jchallenge != nullptr)
            env->DeleteLocalRef(jchallenge);
        if (jstate != nullptr)
            env->DeleteLocalRef(jstate);
        callback_exception(env);
    }

  private:
    bool start_locked()
    {
        // A terminal stop (service destruction/request_stop or destructor) is
        // permanent: never start another worker after it.
        if (terminal_stop_.load())
            return false;
        client_ = std::make_shared<monirvpn::OvpnClient>(this);
        client_->set_block_unused_families(block_unused_families_);
        stop_requested_.store(false);
        {
            std::lock_guard<std::mutex> done_lock(done_mutex_);
            running_ = true;
        }
        try
        {
            thread_ = std::thread([this]()
                                  { run(); });
        }
        catch (...)
        {
            {
                std::lock_guard<std::mutex> done_lock(done_mutex_);
                running_ = false;
            }
            done_cv_.notify_all();
            client_.reset();
            throw;
        }
        return true;
    }

    void wipe_credentials_locked()
    {
        secure_wipe(username_);
        secure_wipe(password_);
        secure_wipe(response_);
        secure_wipe(key_password_);
        secure_wipe(dynamic_cookie_);
    }

    void run()
    {
        JNIEnv *env = nullptr;
        bool attached = false;
        if (vm_ != nullptr && vm_->GetEnv(reinterpret_cast<void **>(&env), JNI_VERSION_1_6) == JNI_EDETACHED)
        {
            if (vm_->AttachCurrentThread(&env, nullptr) == JNI_OK)
                attached = true;
        }

        std::shared_ptr<monirvpn::OvpnClient> client;
        std::string config;
        std::string username;
        std::string password;
        std::string response;
        std::string key_password;
        std::string dynamic_cookie;
        bool strict_compression = false;
        {
            std::lock_guard<std::mutex> lock(mutex_);
            client = client_;
            config = config_;
            username = username_;
            password = password_;
            response = response_;
            key_password = key_password_;
            dynamic_cookie = dynamic_cookie_;
            strict_compression = strict_compression_;
            // Credentials are needed only on this stack for provide_creds, so
            // do not keep a second plaintext copy in the session object while
            // the connection is running. A challenge response supplies them
            // again through respond_to_challenge().
            wipe_credentials_locked();
        }

        if (client)
        {
            openvpn::ClientAPI::Status status;
            if (!stop_requested_.load())
            {
                openvpn::ClientAPI::Config cfg;
                ConfigWiper cfg_wiper{cfg};
                cfg.content = config;
                cfg.guiVersion = "OpenVPNClient Android 1.0.0";
                cfg.info = true;
                cfg.echo = true;
                cfg.autologinSessions = true;
                cfg.retryOnAuthFailed = false;
                // Keep the Android TUN interface (and its routes/DNS) up across
                // Core's internal reconnects and PAUSE/RESUME cycles. Core reuses
                // the persisted descriptor when the captured tun options are
                // equal and calls tun_builder_establish() again otherwise, so
                // Android atomically replaces the interface. The final
                // disconnect closes the fd and tears the interface down.
                cfg.tunPersist = true;
                cfg.clockTickMS = 0;
                cfg.connTimeout = 60;
                // Android TLS floor: never negotiate below TLS 1.2. Core only
                // raises the floor (it will not lower a stricter profile value,
                // e.g. tls-version-min 1.3). Core's override keyword is
                // "tls_1_2", not "1.2".
                cfg.tlsVersionMinOverride = "tls_1_2";
                // Compatibility: some providers push asymmetric (server -> client)
                // LZO compression. Core's default ("no") tears the session down with
                // COMPRESS_ERROR right after CONNECTED; "asym" accepts exactly that
                // legacy server-side mode while still refusing symmetric compression.
                // Strict policy (#19) keeps "no": the generated core patch then fails
                // the connection with a clear error when a server pushes a real
                // compressor instead of silently degrading to asymmetric mode.
                cfg.compressionMode = strict_compression ? "no" : "asym";
                cfg.privateKeyPassword = key_password;
                cfg.googleDnsFallback = false;
                cfg.synchronousDnsLookup = false;
                cfg.enableRouteEmulation = true;

                try
                {
                    const auto eval = client->eval_config(cfg);
                    secure_wipe(cfg.content);
                    secure_wipe(cfg.privateKeyPassword);
                    // eval_config has copied the parsed options into Core; the
                    // raw profile text is no longer needed on this stack.
                    secure_wipe(config);
                    if (eval.error)
                    {
                        wipe_stack_credentials(config, username, password, response, key_password, dynamic_cookie);
                        on_event("PROFILE_REJECTED", eval.message, true, true);
                        status.error = true;
                        status.message = eval.message;
                    }
                    else if (stop_requested_.load())
                    {
                        // Stop arrived before credentials were handed to Core.
                        wipe_stack_credentials(config, username, password, response, key_password, dynamic_cookie);
                    }
                    else
                    {
                        openvpn::ClientAPI::ProvideCreds creds;
                        ProvideCredsWiper creds_wiper{creds};
                        creds.username = username;
                        creds.password = password;
                        creds.response = response;
                        creds.dynamicChallengeCookie = dynamic_cookie;
                        const auto creds_status = client->provide_creds(creds);
                        wipe_provide_creds(creds);
                        // Core now owns the only copy needed for the session.
                        // Wipe the stack copies before connect() blocks.
                        wipe_stack_credentials(config, username, password, response, key_password, dynamic_cookie);
                        if (creds_status.error)
                        {
                            on_event("CREDENTIALS_REJECTED", creds_status.message, true, true);
                            status = creds_status;
                        }
                        else if (stop_requested_.load())
                        {
                            // Stop arrived while credentials were being provided.
                        }
                        else
                        {
                            status = client->connect();
                        }
                    }
                }
                catch (const std::exception &e)
                {
                    wipe_stack_credentials(config, username, password, response, key_password, dynamic_cookie);
                    status.error = true;
                    status.message = e.what();
                }
                catch (...)
                {
                    wipe_stack_credentials(config, username, password, response, key_password, dynamic_cookie);
                    status.error = true;
                    status.message = "Unknown native engine failure";
                }
            }

            // Idempotent: normally already wiped before connect() blocked.
            wipe_stack_credentials(config, username, password, response, key_password, dynamic_cookie);

            // A dynamic challenge intentionally ends the blocking connect() call.
            // Keep the session object alive so the app can supply the response and
            // start a fresh connect with the server-provided cookie.
            const bool challenge_pending = dynamic_challenge_pending_.load();
            if (!challenge_pending)
                on_event("SESSION_FINISHED", status.message, status.error, false);
        }
        else
        {
            wipe_stack_credentials(config, username, password, response, key_password, dynamic_cookie);
        }

        {
            std::lock_guard<std::mutex> done_lock(done_mutex_);
            running_ = false;
        }
        done_cv_.notify_all();
        if (attached && vm_ != nullptr)
            vm_->DetachCurrentThread();
    }

    JNIEnv *env_for_callback()
    {
        if (vm_ == nullptr)
            return nullptr;
        JNIEnv *env = nullptr;
        const jint result = vm_->GetEnv(reinterpret_cast<void **>(&env), JNI_VERSION_1_6);
        if (result == JNI_EDETACHED)
        {
            if (vm_->AttachCurrentThread(&env, nullptr) != JNI_OK)
                return nullptr;
            if (g_callback_thread_key_created.load())
                pthread_setspecific(g_callback_thread_key, reinterpret_cast<void *>(1));
        }
        else if (result != JNI_OK)
        {
            return nullptr;
        }
        return env;
    }

    JavaVM *vm_ = nullptr;
    jobject callbacks_ = nullptr;
    jmethodID event_mid_ = nullptr;
    jmethodID log_mid_ = nullptr;
    jmethodID tun_mid_ = nullptr;
    jmethodID protect_mid_ = nullptr;
    jmethodID challenge_mid_ = nullptr;

    mutable std::mutex mutex_;
    std::mutex done_mutex_;
    std::condition_variable done_cv_;
    std::shared_ptr<monirvpn::OvpnClient> client_;
    std::thread thread_;
    std::atomic<bool> running_{false};
    std::atomic<bool> stop_requested_{false};
    std::atomic<bool> terminal_stop_{false};
    std::atomic<bool> dynamic_challenge_pending_{false};
    std::string config_;
    std::string username_;
    std::string password_;
    std::string response_;
    std::string key_password_;
    std::string dynamic_cookie_;
    bool block_unused_families_ = true;
    bool strict_compression_ = false;
};

JniSession *from_handle(jlong handle)
{
    return reinterpret_cast<JniSession *>(handle);
}

std::string eval_config_json(const std::string &content)
{
    using namespace monirvpn;
    using namespace openvpn;
    ClientAPI::OpenVPNClientHelper helper;
    ClientAPI::Config cfg;
    cfg.content = content;
    const auto eval = helper.eval_config(cfg);
    std::ostringstream os;
    os << '{';
    os << "\"error\":" << bool_json(eval.error);
    os << ",\"message\":\"" << json_escape(sanitize_error(eval.message)) << '"';
    os << ",\"profileName\":\"" << json_escape(eval.profileName) << '"';
    os << ",\"friendlyName\":\"" << json_escape(eval.friendlyName) << '"';
    os << ",\"autologin\":" << bool_json(eval.autologin);
    os << ",\"userlockedUsername\":\"" << json_escape(eval.userlockedUsername) << '"';
    os << ",\"staticChallenge\":\"" << json_escape(eval.staticChallenge) << '"';
    os << ",\"staticChallengeEcho\":" << bool_json(eval.staticChallengeEcho);
    os << ",\"privateKeyPasswordRequired\":" << bool_json(eval.privateKeyPasswordRequired);
    os << ",\"allowPasswordSave\":" << bool_json(eval.allowPasswordSave);
    os << ",\"externalPki\":" << bool_json(eval.externalPki);
    os << ",\"remoteHost\":\"" << json_escape(eval.remoteHost) << '"';
    os << ",\"remotePort\":\"" << json_escape(eval.remotePort) << '"';
    os << ",\"remoteProto\":\"" << json_escape(eval.remoteProto) << '"';
    os << ",\"serverList\":[";
    bool first = true;
    for (const auto &server : eval.serverList)
    {
        if (!first)
            os << ',';
        first = false;
        os << "{\"server\":\"" << json_escape(server.server)
           << "\",\"friendlyName\":\"" << json_escape(server.friendlyName) << "\"}";
    }
    os << "]}";
    return os.str();
}

} // namespace

extern "C" JNIEXPORT jlong JNICALL
Java_com_smhasnan_openvpn_nativevpn_OpenVpnNative_createSession(JNIEnv *env, jobject, jobject callbacks)
{
    if (callbacks == nullptr)
        return 0;
    try
    {
        return reinterpret_cast<jlong>(new JniSession(env, callbacks));
    }
    catch (...)
    {
        return 0;
    }
}

extern "C" JNIEXPORT void JNICALL
Java_com_smhasnan_openvpn_nativevpn_OpenVpnNative_destroySession(JNIEnv *, jobject, jlong handle)
{
    delete from_handle(handle);
}

extern "C" JNIEXPORT jbyteArray JNICALL
Java_com_smhasnan_openvpn_nativevpn_OpenVpnNative_evalConfig(JNIEnv *env, jobject, jbyteArray config)
{
    std::string content = bytes_to_std(env, config);
    std::string out;
    try
    {
        out = eval_config_json(content);
    }
    catch (const std::exception &e)
    {
        out = std::string("{\"error\":true,\"message\":\"") + json_escape(sanitize_error(e.what())) + "\"}";
    }
    catch (...)
    {
        out = "{\"error\":true,\"message\":\"Unsupported or malformed profile\"}";
    }
    secure_wipe(content);
    return bytes_to_java(env, out);
}

extern "C" JNIEXPORT jbyteArray JNICALL
Java_com_smhasnan_openvpn_nativevpn_OpenVpnNative_mergeConfig(JNIEnv *env, jobject, jbyteArray path)
{
    using namespace monirvpn;
    using namespace openvpn;
    const std::string path_str = bytes_to_std(env, path);
    std::string out;
    try
    {
        ClientAPI::OpenVPNClientHelper helper;
        const auto merged = helper.merge_config(path_str, true);
        std::ostringstream os;
        os << '{';
        os << "\"status\":\"" << json_escape(merged.status) << '"';
        os << ",\"errorText\":\"" << json_escape(sanitize_error(merged.errorText)) << '"';
        os << ",\"basename\":\"" << json_escape(merged.basename) << '"';
        os << ",\"content\":\"" << json_escape(merged.profileContent) << '"';
        os << ",\"refCount\":" << merged.refPathList.size();
        os << '}';
        out = os.str();
    }
    catch (const std::exception &e)
    {
        out = std::string("{\"status\":\"ERROR\",\"errorText\":\"") + json_escape(sanitize_error(e.what())) + "\"}";
    }
    catch (...)
    {
        out = "{\"status\":\"ERROR\",\"errorText\":\"Unable to read profile\"}";
    }
    return bytes_to_java(env, out);
}

extern "C" JNIEXPORT jboolean JNICALL
Java_com_smhasnan_openvpn_nativevpn_OpenVpnNative_connect(JNIEnv *env,
                                                          jobject,
                                                          jlong handle,
                                                          jbyteArray config,
                                                          jbyteArray username,
                                                          jbyteArray password,
                                                          jbyteArray response,
                                                          jbyteArray keyPassword,
                                                          jboolean blockUnusedFamilies,
                                                          jboolean strictCompression)
{
    auto *session = from_handle(handle);
    if (session == nullptr)
        return JNI_FALSE;
    std::string config_str = bytes_to_std(env, config);
    std::string username_str = bytes_to_std(env, username);
    std::string password_str = bytes_to_std(env, password);
    std::string response_str = bytes_to_std(env, response);
    std::string key_password_str = bytes_to_std(env, keyPassword);
    bool result = false;
    try
    {
        result = session->connect(config_str,
                                  username_str,
                                  password_str,
                                  response_str,
                                  key_password_str,
                                  blockUnusedFamilies == JNI_TRUE,
                                  strictCompression == JNI_TRUE);
    }
    catch (...)
    {
        result = false;
    }
    secure_wipe(config_str);
    secure_wipe(username_str);
    secure_wipe(password_str);
    secure_wipe(response_str);
    secure_wipe(key_password_str);
    return result ? JNI_TRUE : JNI_FALSE;
}

extern "C" JNIEXPORT void JNICALL
Java_com_smhasnan_openvpn_nativevpn_OpenVpnNative_stop(JNIEnv *, jobject, jlong handle)
{
    if (auto *session = from_handle(handle))
        session->request_stop();
}

extern "C" JNIEXPORT void JNICALL
Java_com_smhasnan_openvpn_nativevpn_OpenVpnNative_disconnect(JNIEnv *, jobject, jlong handle)
{
    if (auto *session = from_handle(handle))
        session->disconnect();
}

extern "C" JNIEXPORT jboolean JNICALL
Java_com_smhasnan_openvpn_nativevpn_OpenVpnNative_respondToChallenge(JNIEnv *env,
                                                                    jobject,
                                                                    jlong handle,
                                                                    jbyteArray response,
                                                                    jbyteArray username,
                                                                    jbyteArray password,
                                                                    jbyteArray keyPassword)
{
    auto *session = from_handle(handle);
    if (session == nullptr)
        return JNI_FALSE;
    std::string response_str = bytes_to_std(env, response);
    std::string username_str = bytes_to_std(env, username);
    std::string password_str = bytes_to_std(env, password);
    std::string key_password_str = bytes_to_std(env, keyPassword);
    bool result = false;
    try
    {
        result = session->respond_to_challenge(response_str, username_str, password_str, key_password_str);
    }
    catch (...)
    {
        result = false;
    }
    secure_wipe(response_str);
    secure_wipe(username_str);
    secure_wipe(password_str);
    secure_wipe(key_password_str);
    return result ? JNI_TRUE : JNI_FALSE;
}

extern "C" JNIEXPORT jboolean JNICALL
Java_com_smhasnan_openvpn_nativevpn_OpenVpnNative_reconnect(JNIEnv *, jobject, jlong handle, jint seconds)
{
    if (auto *session = from_handle(handle))
        return session->reconnect(static_cast<int>(seconds)) ? JNI_TRUE : JNI_FALSE;
    return JNI_FALSE;
}

extern "C" JNIEXPORT jboolean JNICALL
Java_com_smhasnan_openvpn_nativevpn_OpenVpnNative_resume(JNIEnv *, jobject, jlong handle)
{
    if (auto *session = from_handle(handle))
        return session->resume() ? JNI_TRUE : JNI_FALSE;
    return JNI_FALSE;
}

extern "C" JNIEXPORT jbyteArray JNICALL
Java_com_smhasnan_openvpn_nativevpn_OpenVpnNative_getStats(JNIEnv *env, jobject, jlong handle)
{
    if (auto *session = from_handle(handle))
        return bytes_to_java(env, session->stats_json());
    return bytes_to_java(env, "{}");
}

extern "C" JNIEXPORT jbyteArray JNICALL
Java_com_smhasnan_openvpn_nativevpn_OpenVpnNative_getConnectionInfo(JNIEnv *env, jobject, jlong handle)
{
    if (auto *session = from_handle(handle))
        return bytes_to_java(env, session->connection_info_json());
    return bytes_to_java(env, "{}");
}

extern "C" JNIEXPORT jboolean JNICALL
Java_com_smhasnan_openvpn_nativevpn_OpenVpnNative_isRunning(JNIEnv *, jobject, jlong handle)
{
    if (auto *session = from_handle(handle))
        return session->is_running() ? JNI_TRUE : JNI_FALSE;
    return JNI_FALSE;
}

extern "C" JNIEXPORT jbyteArray JNICALL
Java_com_smhasnan_openvpn_nativevpn_OpenVpnNative_engineInfo(JNIEnv *env, jobject)
{
    std::string out;
    try
    {
        openvpn::ClientAPI::OpenVPNClientHelper helper;
        std::ostringstream os;
        os << '{';
        os << "\"coreVersion\":\"" << json_escape(OPENVPN_VERSION) << '"';
        os << ",\"platform\":\"" << json_escape(helper.platform()) << '"';
        os << ",\"copyright\":\"" << json_escape(helper.copyright()) << '"';
        os << '}';
        out = os.str();
    }
    catch (...)
    {
        out = "{\"coreVersion\":\"unknown\",\"platform\":\"unknown\",\"copyright\":\"\"}";
    }
    return bytes_to_java(env, out);
}

extern "C" JNIEXPORT jbyteArray JNICALL
Java_com_smhasnan_openvpn_nativevpn_OpenVpnNative_selfTest(JNIEnv *env, jobject)
{
    std::string out;
    try
    {
        openvpn::ClientAPI::OpenVPNClientHelper helper;
        const std::string result = helper.crypto_self_test();
        bool ok = true;
        bool found_status = false;
        std::size_t pos = 0;
        while ((pos = result.find("status=", pos)) != std::string::npos)
        {
            found_status = true;
            pos += 7;
            const int value = std::atoi(result.c_str() + pos);
            if (value != 0)
                ok = false;
        }
        if (!result.empty() && !found_status)
            ok = false;
        if (result.find("not compiled") != std::string::npos)
            ok = false;
        std::ostringstream os;
        os << '{';
        os << "\"ok\":" << (ok ? "true" : "false");
        os << ",\"message\":\"" << json_escape(sanitize_error(result)) << '"';
        os << '}';
        out = os.str();
    }
    catch (const std::exception &e)
    {
        out = std::string("{\"ok\":false,\"message\":\"") + json_escape(sanitize_error(e.what())) + "\"}";
    }
    catch (...)
    {
        out = "{\"ok\":false,\"message\":\"Native self-test failed\"}";
    }
    return bytes_to_java(env, out);
}

extern "C" JNIEXPORT jint JNICALL JNI_OnLoad(JavaVM *vm, void *)
{
    g_vm.store(vm);
    if (pthread_key_create(&g_callback_thread_key, detach_callback_thread) == 0)
        g_callback_thread_key_created.store(true);
    return JNI_VERSION_1_6;
}
