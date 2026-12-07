# mx4 = duck.funtik.tech: MTA на хосте прокси кликов click.funtik.tech и прогрев mx3 + mx4

Статус на 2026-12-07 (09:05 UTC): пакет 0.9.0, hostname `duck.funtik.tech`, IPv6 на eth0 выключен, конфиг с mx3 (новый ключ API, лимиты прогрева), ufw включён, `sendry` enabled + active, панель достаёт `/health`. A `duck` есть. Осталось: PTR, IP в `_spf.semena.run`, `web.yaml` панели, раскатка доменов, тест, прогрев. `click.funtik.tech` проверен после каждого шага — работает. Общая инструкция — [new-mta-server.ru.md](new-mta-server.ru.md), здесь только то, чем этот хост отличается, и план прогрева.

## Имена

Один сервер, два имени на одном IP:

| Имя | Для чего | DNS |
|---|---|---|
| `duck.funtik.tech` | MTA: hostname, HELO, PTR, `base_url` в панели, inventory | A, PTR → `duck.funtik.tech`. IPv6 на `eth0` отключён, AAAA не нужен |
| `click.funtik.tech` | клики, пиксель, отписка (nginx) | только A (уже есть), PTR не нужен |

Почтовики сверяют три вещи: PTR IP-адреса, имя в HELO и A/AAAA этого имени. Все три должны сходиться на `duck.funtik.tech`. Записи `duck` в Cloudflare — без проксирования (серое облако).

## Что на сервере (снято 07.12.2026, только чтение)

| Что | Значение |
|---|---|
| ОС | Ubuntu 26.04.1, Timeweb Cloud (СПб), hostname `spb-3-vm-ckcu` |
| IPv4 | 176.57.214.169 |
| IPv6 | был `2a03:6f01:1:2::2:3ccb` (dhcp6 в netplan от cloud-init). Решено отключить на `eth0`, см. шаг 1а |
| Исходящий 25 | **открыт** по IPv4 и IPv6 (Gmail, Mail.ru) |
| Слушают | nginx 80/443, sshd 22, zabbix_agentd 10050, systemd-resolved 53 на localhost. 25, 587, 8080 свободны |
| nginx | `click.funtik.tech`, `proxy_pass https://sendry.soroka.app`, сертификат `/etc/letsencrypt/live/click.funtik.tech/`, продлевает `certbot.timer` через nginx-плагин |
| Zabbix | агент мониторинга Timeweb, опрашивают `92.53.116.12`, `92.53.116.111`, `92.53.116.119` |
| Firewall | нет: ufw inactive, iptables пустой, nftables пустой. Снаружи фильтр Timeweb, внешний скан портов ничего не говорит |
| Почтовые пакеты | postfix/exim нет; certbot есть |
| `deploy` | создан, ключ `~/sendry-deploy`, sudo без пароля работает |
| Версия на mx1–mx3 | 0.9.0 |

## Чего не сломать: прокси кликов и пикселя

| Риск | Что делаем |
|---|---|
| sendry с ACME слушает порт 80 для выпуска сертификата, а 80 занят nginx | `smtp.tls.acme.enabled: false` (как на mx1/mx3). **Не** выполнять `sendry tls renew` и cron из шага 4 общей инструкции. Для исходящей почты сертификат не нужен |
| ufw с `default deny` закроет 80/443 и zabbix | правила для 80, 443 и 10050 (с адресов Timeweb) добавить **до** `ufw enable` |
| Перезапуск панели после правки `web.yaml` | nginx проксирует в панель, на несколько секунд клики и пиксель дадут 502. Делать в тихое время, не во время рассылки |
| Смена `hostname` | на nginx и certbot не влияет |
| Один IP у отправителя и у домена ссылок | если IP mx4 попадёт в блок-лист (Spamhaus SBL и др.), часть фильтров начнёт штрафовать письма **со всех** MTA за ссылки на `click.funtik.tech`, потому что они проверяют IP хоста ссылки. Поэтому прогрев mx4 особенно аккуратный. Если будет проблема — прокси или MTA переносится на отдельный IP |

`upgrade.yml` (кнопка Deploy) трогает только пакет `sendry` и сервисы `sendry`/`sendry-web`, nginx не задевает.

## 0. DNS и Timeweb

1. **Cloudflare, зона `funtik.tech`:** `duck  A  176.57.214.169`, серое облако.
2. **Timeweb, PTR:** `176.57.214.169 → duck.funtik.tech` (сервер → Сеть → IP → обратная зона, или через поддержку).
3. **SPF**, Cloudflare, зона `semena.run`, TXT `_spf.semena.run` — дописать `ip4:176.57.214.169`:
   ```
   v=spf1 ip4:77.42.38.2 ip4:49.13.12.61 ip6:2a01:4f9:c014:d3a3::1 ip6:2a01:4f8:c013:2c17::1 ip4:162.55.35.18 ip6:2a01:4f8:c016:caed::1 ip4:176.57.214.169 ~all
   ```
   Домены, где IP MTA вписаны в SPF напрямую, без `include:_spf.semena.run`, новый сервер не получат — их править отдельно.
4. `click.funtik.tech` не трогаем. DKIM менять не нужно.

Проверка с ноутбука:

```
dig +short @1.1.1.1 duck.funtik.tech A          # 176.57.214.169
dig +short @1.1.1.1 -x 176.57.214.169           # duck.funtik.tech.
dig +short @1.1.1.1 _spf.semena.run TXT
```

## 1. Пакет

mx4 в `ansible/inventory/prod.yml` записан как `duck.funtik.tech`. Пока A-записи `duck` нет, адрес подставляется вручную (`-e ansible_host=…`):

```
cd ansible
~/ansible-venv/bin/ansible-playbook -i inventory/prod.yml playbooks/upgrade.yml -l mx4 -e sendry_version=0.9.0 -e ansible_host=176.57.214.169 --private-key ~/sendry-deploy
```

Ожидаем `installed: none`, `failed=0`. Затем:

```
sudo hostnamectl set-hostname duck.funtik.tech
```

Если задан секрет `DEPLOY_KNOWN_HOSTS` — дописать в него `ssh-keyscan duck.funtik.tech` (после появления A-записи), иначе кнопка Deploy упадёт на mx4 и **не выкатит панель**. До этого изменения inventory в main не мержить.

## 1а. Отключить IPv6 на eth0

Только на внешнем интерфейсе: на `lo` IPv6 остаётся (sshd слушает `[::]:22`), nginx слушает только IPv4.

```
echo 'net.ipv6.conf.eth0.disable_ipv6 = 1' | sudo tee /etc/sysctl.d/90-disable-ipv6-eth0.conf
sudo sysctl -p /etc/sysctl.d/90-disable-ipv6-eth0.conf
ip -6 addr show dev eth0 scope global      # пусто
nc -6 -vz -w 5 gmail-smtp-in.l.google.com 25   # должно не соединиться
```

Файл в `/etc/sysctl.d/` действует и после перезагрузки (udev применяет `net.ipv6.conf.eth0.*` при появлении интерфейса). После ближайшей перезагрузки проверить `ip -6 addr show dev eth0 scope global`.

## 2. Конфиг

Взять `/etc/sendry/config.yaml` с mx3 (там уже `allowed_ips`) и поменять:

| Параметр | Значение |
|---|---|
| `server.hostname`, `smtp.domain` | `duck.funtik.tech` |
| `smtp.tls.acme.enabled` | `false` (или секции `tls` нет) |
| `api.api_key` | новый, `openssl rand -hex 32` |
| `api.allowed_ips` | `46.224.65.96`, `2a01:4f8:c013:ddcd::1` (панель) |
| `api.listen_addr` | `:8080` (свободен) |
| `rate_limit.recipient_domains` | лимиты прогрева, см. ниже |

Секции `tls` в конфиге mx3 нет, ACME там не включён — так и оставляем.

С ноутбука: копия конфига mx3 во временный файл на mx4 (секреты идут через ноутбук, на диск ноутбука не пишутся):

```
ssh -i ~/sendry-deploy deploy@sendry-marketing.semena.run 'sudo cat /etc/sendry/config.yaml' \
  | ssh -i ~/sendry-deploy deploy@176.57.214.169 'umask 077; cat > ~/config.yaml'
```

На mx4: имя, новый ключ API, лимиты прогрева (вставляются в конец секции `rate_limit`, перед `api:`):

```
cd ~
sed -i -e 's/sendry-marketing\.semena\.run/duck.funtik.tech/g' \
       -e 's/^# Sendry configuration for mx3.*/# Sendry configuration for mx4 (duck.funtik.tech), copied from mx3 on 2026-12-07/' \
       -e "s/^  api_key: .*/  api_key: \"$(openssl rand -hex 32)\"/" config.yaml
cat > warmup.yaml <<'YAML'
  # Warm-up limits (docs/mx4-duck-funtik.ru.md), raise along the plan
  recipient_domains:
    gmail.com:  { messages_per_hour: 50, messages_per_day: 300 }
    mail.ru:    { messages_per_hour: 50, messages_per_day: 300 }
    yandex.ru:  { messages_per_hour: 50, messages_per_day: 300 }
  default_recipient_domain: { messages_per_hour: 200, messages_per_day: 1000 }

YAML
awk 'FNR==NR {blk = blk $0 "\n"; next} /^api:/ {printf "%s", blk} {print}' warmup.yaml config.yaml > config.new && mv config.new config.yaml && rm warmup.yaml
grep -nE 'hostname:|domain:|^  api_key:|recipient' config.yaml
sudo sendry config validate -c ~/config.yaml
sudo install -o root -g sendry -m 640 ~/config.yaml /etc/sendry/config.yaml && rm ~/config.yaml
```

`grep` должен показать `duck.funtik.tech` в `hostname` и `domain`, новый `api_key` и блок `recipient_domains`; валидация — `Configuration is valid`. Ключ API потом нужен для `web.yaml` панели: `sudo grep '^  api_key' /etc/sendry/config.yaml`.

## 3. Firewall

```
sudo ufw default deny incoming
sudo ufw default allow outgoing
sudo ufw allow 22/tcp
sudo ufw allow 80/tcp
sudo ufw allow 443/tcp
sudo ufw allow 25/tcp
for ip in 92.53.116.12 92.53.116.111 92.53.116.119; do sudo ufw allow from $ip to any port 10050 proto tcp; done
sudo ufw allow from 46.224.65.96 to any port 8080 proto tcp
sudo ufw allow from 2a01:4f8:c013:ddcd::1 to any port 8080 proto tcp
sudo ufw --force enable
sudo ufw status verbose
```

Сразу после — проверка прокси (шаг 4) и что сервер в панели Timeweb показывает мониторинг.

## 4. Запуск и проверка, что прокси жив

Запускать, когда DNS из шага 0 готов (иначе письма по IPv6 и без PTR будут отклоняться; для теста без отправки можно и раньше).

```
sudo systemctl enable --now sendry
curl -s http://127.0.0.1:8080/health
```

С ноутбука:

```
curl -s -o /dev/null -w '%{http_code} %{content_type}\n' https://click.funtik.tech/t/o/test   # 200 image/gif
curl -s -o /dev/null -w '%{http_code}\n' https://click.funtik.tech/                          # 404
```

## 6. Панель

На `sendry.soroka.app` в `/etc/sendry/web.yaml` (в тихое время, см. выше):

```yaml
sendry:
  servers:
    # ... mx1, mx2, mx3 как есть
    - name: "mx4"
      base_url: "http://duck.funtik.tech:8080"
      api_key: "<ключ из шага 2>"
      env: "prod"
  multi_send:
    strategy: weighted
    weights:
      mx1: 10
      mx2: 10
      mx3: 0
      mx4: 0
```

Зачем веса: письма через API панели (`/api/v1/send`) идут на все серверы, где раскатан домен. С `round_robin` mx3 и mx4 сразу получили бы по четверти всего потока. С весом 0 сервер в API-отправку не попадает, а рассылки идут на те серверы, которые отмечены в мастере кампании. Серверы, не перечисленные в `weights`, получают вес 1, поэтому mx1 и mx2 указать обязательно.

```
sudo sendry-web config validate -c /etc/sendry/web.yaml
sudo systemctl restart sendry-web
```

В «Серверах» mx4 зелёный. Затем раскатать на mx3 и mx4 домены, с которых пойдут рассылки (Домены → домен → Deploy), и проверить DKIM, как в шаге 7 общей инструкции.

## 7. Тест

С каждого из mx3/mx4: «Тестовое письмо» из панели на свой Gmail, Mail.ru, Яндекс и на mail-tester.com. В заголовках `spf=pass`, `dkim=pass`, `dmarc=pass`; mail-tester ≥ 9, PTR зелёный; `sendry ip check 176.57.214.169` чистый, mail-tester видит HELO `duck.funtik.tech`.

## 8. Прогрев mx3 и mx4

Оба IP холодные. Рассылки на прогрев запускаются из мастера кампании: «Ещё настройки → серверы» — отметить **только mx3 и mx4**, «Поровну». Объём регулируется получателями: отдельный сегмент/список самых активных (открывали за последние 30–90 дней), каждый день новая порция.

План на **один** IP в сутки (на двоих — вдвое больше):

| День | Писем на IP | Условие перехода дальше |
|---|---|---|
| 1 | 50 | |
| 2 | 100 | |
| 3 | 200 | |
| 4 | 400 | отказы (bounce) < 2 %, жалобы < 0,1 %, |
| 5 | 700 | нет блоков и временных отказов 4xx |
| 6–7 | 1 000 | от Mail.ru / Gmail / Яндекса |
| 8–14 | +30–50 % в день | |
| 15+ | до рабочего объёма | |

Если пошли 4xx «rate limited» / «try again later» или жалобы — держать объём день-два, не расти. Если 5xx блок — остановить IP, разбираться.

Страховка на самих mx3/mx4 — лимиты по почтовикам в `config.yaml`. Сверх лимита письмо не теряется, а откладывается в очереди до следующего часа (`deferred`). На старт:

```yaml
rate_limit:
  recipient_domains:
    gmail.com:  { messages_per_hour: 50, messages_per_day: 300 }
    mail.ru:    { messages_per_hour: 50, messages_per_day: 300 }
    yandex.ru:  { messages_per_hour: 50, messages_per_day: 300 }
  default_recipient_domain: { messages_per_hour: 200, messages_per_day: 1000 }
```

Поднимать вместе с планом (правка конфига + `systemctl restart sendry`). Почтовики с алиасами (bk.ru, list.ru, inbox.ru = Mail.ru; ya.ru = Яндекс) лимитируются по своему домену отдельно, это нормально для старта.

Мониторинг: Google Postmaster Tools и postmaster.mail.ru для отправляющих доменов, страница задания отправки (типы ошибок), `sendry ip check` по обоим IP раз в день.

Когда прогрев закончен: веса mx3/mx4 в `web.yaml` поднять до уровня mx1/mx2, лимиты `recipient_domains` убрать или поднять до рабочих.
